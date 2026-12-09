#include "agent.h"

#include <arpa/inet.h>
#include <ifaddrs.h>
#include <inttypes.h>
#include <net/if.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static json_object *addresses(void)
{
    json_object *items = json_object_new_array();
    struct ifaddrs *interfaces;
    if (getifaddrs(&interfaces) != 0)
        return items;
    for (struct ifaddrs *entry = interfaces; entry; entry = entry->ifa_next) {
        if (!entry->ifa_addr || (entry->ifa_flags & IFF_LOOPBACK))
            continue;
        int family = entry->ifa_addr->sa_family;
        const void *address;
        if (family == AF_INET)
            address = &((struct sockaddr_in *)entry->ifa_addr)->sin_addr;
        else if (family == AF_INET6) {
            const struct in6_addr *ipv6 = &((struct sockaddr_in6 *)entry->ifa_addr)->sin6_addr;
            if (IN6_IS_ADDR_LINKLOCAL(ipv6))
                continue;
            address = ipv6;
        } else {
            continue;
        }
        char ip[INET6_ADDRSTRLEN];
        if (inet_ntop(family, address, ip, sizeof(ip)))
            json_object_array_add(items, json_object_new_string(ip));
    }
    freeifaddrs(interfaces);
    return items;
}

json_object *facts(const Agent *agent)
{
    char host[256] = {0};
    if (gethostname(host, sizeof(host) - 1) != 0 || !*host)
        strcpy(host, "openwrt");
    json_object *body = json_object_new_object();
    set_string(body, "hostname", host);
    set_string(body, "os", "linux");
    set_string(body, "arch", HA_ARCH);
    set_string(body, "agent_version", HA_VERSION);
    set_string(body, "ssh_user", *agent->user ? agent->user : "root");
    json_object_object_add(body, "ssh_port", json_object_new_int(agent->port ? agent->port : 22));
    json_object_object_add(body, "addresses", addresses());
    json_object *protocols = json_object_new_array();
    json_object_array_add(protocols, json_object_new_int(1));
    json_object_object_add(body, "control_protocols", protocols);
    Buffer mac = {0};
    if (read_file("/sys/class/net/eth0/address", &mac) == 0 && mac.length >= 17) {
        mac.data[17] = 0;
        set_string(body, "mac", mac.data);
    }
    free(mac.data);
    return body;
}

static bool lifetime(json_object *source, const char *key, json_object *target,
                     const char *wire_key, time_t now)
{
    json_object *value = member(source, key);
    if (!value)
        return true;
    int64_t seconds = json_object_get_int64(value);
    char formatted[32];
    return json_object_is_type(value, json_type_int) && seconds > 0 &&
        seconds <= UINT32_MAX && timestamp(now + seconds, formatted) == 0 &&
        json_object_object_add(target, wire_key, json_object_new_string(formatted)) == 0;
}

static json_object *prefix_item(json_object *entry, time_t now)
{
    struct in6_addr ip;
    if (inet_pton(AF_INET6, string_value(entry, "address"), &ip) != 1 ||
        (ip.s6_addr[0] & 0xe0) != 0x20)
        return NULL;
    int mask = json_object_get_int(member(entry, "mask"));
    if (mask < 1 || mask > 128)
        mask = 64;
    for (int bit = mask; bit < 128; bit++)
        ip.s6_addr[bit / 8] &= (unsigned char)~(0x80 >> (bit % 8));
    char address[INET6_ADDRSTRLEN], cidr[INET6_ADDRSTRLEN + 5];
    if (!inet_ntop(AF_INET6, &ip, address, sizeof(address)))
        return NULL;
    snprintf(cidr, sizeof(cidr), "%s/%d", address, mask);
    json_object *item = json_object_new_object();
    set_string(item, "prefix", cidr);
    if (lifetime(entry, "preferred", item, "preferred_until", now) &&
        lifetime(entry, "valid", item, "valid_until", now))
        return item;
    json_object_put(item);
    return NULL;
}

static json_object *read_prefixes(const Agent *agent, time_t now)
{
    char interface[256];
    snprintf(interface, sizeof(interface), "network.interface.%s", agent->interface);
    char *args[] = {"ubus", "-t", "5", "call", interface, "status", NULL};
    Buffer output = {0};
    json_object *status = capture("ubus", args, &output) == 0 ?
        parse_json(output.data, output.length) : NULL;
    free(output.data);
    if (!status)
        return NULL;
    json_object *entries = member(status, "ipv6-prefix-assignment");
    if (!json_object_is_type(entries, json_type_array) || !json_object_array_length(entries))
        entries = member(status, "ipv6-prefix");

    json_object *items = json_object_new_array();
    size_t count = json_object_is_type(entries, json_type_array) ? json_object_array_length(entries) : 0;
    for (size_t i = 0; i < count; i++) {
        json_object *item = prefix_item(json_object_array_get_idx(entries, i), now);
        if (item)
            json_object_array_add(items, item);
    }
    json_object_put(status);
    return items;
}

static void report_prefixes(Agent *agent, const char *mac)
{
    char name[448], path[HA_PATH], url[HA_PATH], observed[32];
    time_t now = time(NULL);
    snprintf(name, sizeof(name), "prefix.%zu.%s.%s", strlen(agent->id), agent->id, agent->network);
    if (state_path(agent, name, path) != 0 || endpoint(agent, "network-prefixes", url) != 0 ||
        timestamp(now, observed) != 0)
        return;
    json_object *prefixes = read_prefixes(agent, now);
    if (!prefixes)
        return;

    Buffer state = {0};
    int read_status = read_file(path, &state);
    char *end = NULL;
    uint64_t revision = state.data && *state.data ? strtoumax(state.data, &end, 10) : 0;
    if (read_status < 0 || (read_status == 0 && (!end || *end)))
        revision = UINT64_MAX;
    free(state.data);

    json_object *payload = json_object_new_object();
    set_string(payload, "network_id", agent->network);
    set_string(payload, "observed_at", observed);
    set_string(payload, "mac", mac);
    json_object_object_add(payload, "prefixes", prefixes);
    for (int attempt = 0; attempt < 2 && revision < UINT64_MAX; attempt++) {
        char serial[32];
        int length = snprintf(serial, sizeof(serial), "%" PRIu64, ++revision);
        if (atomic_write(path, serial, (size_t)length, 0600) != 0)
            break;
        json_object_object_add(payload, "revision", json_object_new_uint64(revision));
        Buffer response = {0};
        long code = exchange(agent, "PUT", url, payload, &response);
        json_object *conflict = code == 409 ? parse_json(response.data, response.length) : NULL;
        free(response.data);
        const char *error = string_value(conflict, "error");
        uint64_t current = json_object_get_uint64(member(conflict, "current_revision"));
        bool retry = (!strcmp(error, "revision_conflict") || !strcmp(error, "revision_content_mismatch")) &&
            json_object_get_uint64(member(conflict, "received_revision")) == revision && current >= revision;
        json_object_put(conflict);
        if (!retry)
            break;
        revision = current;
    }
    json_object_put(payload);
}

static long send_facts(const Agent *agent, json_object *body, bool probe)
{
    char path[HA_PATH];
    if (endpoint(agent, "facts", path) != 0)
        return -1;
    json_object *rt = runtime_facts(agent);
    if (rt)
        json_object_object_add(body, "runtime", rt);
    const char *arch = openwrt_package_arch();
    if (probe && !arch)
        return -1;
    if (arch) {
        json_object *platform = json_object_new_object();
        set_string(platform, "package_arch", arch);
        set_string(platform, "kind", "c");
        json_object_object_add(body, "openwrt", platform);
    }
    long status = exchange(agent, "PUT", path, body, NULL);
    if (arch && !probe && status == 400) {
        json_object_object_del(body, "openwrt");
        status = exchange(agent, "PUT", path, body, NULL);
    }
    return status;
}

int probe_facts(const Agent *agent)
{
    json_object *body = facts(agent);
    long status = send_facts(agent, body, true);
    json_object_put(body);
    return status >= 200 && status < 300 ? 0 : 1;
}

void report(Agent *agent)
{
    json_object *body = facts(agent);
    long status = send_facts(agent, body, false);
    if (status < 200 || status >= 300)
        fprintf(stderr, "homeagent: facts request failed (%ld)\n", status);
    if (agent->report_prefixes && !stopping)
        report_prefixes(agent, string_value(body, "mac"));
    json_object_put(body);
    agent->next_report = time(NULL) + 60;
}
