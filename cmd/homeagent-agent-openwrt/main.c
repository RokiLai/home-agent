#include "agent.h"

#include <ctype.h>
#include <errno.h>
#include <fcntl.h>
#include <stdlib.h>
#include <string.h>
#include <sys/file.h>
#include <sys/stat.h>
#include <unistd.h>

volatile sig_atomic_t stopping;

static void stop(int signal_number)
{
    (void)signal_number;
    stopping = 1;
}

static const char *setting(const char *name, const char *fallback)
{
    const char *value = getenv(name);
    return value && *value ? value : fallback;
}

static bool identifier(const char *value)
{
    return *value && strlen(value) <= 110 &&
        strspn(value, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-") == strlen(value);
}

static int number(const char *text)
{
    char *end;
    long value = strtol(text, &end, 10);
    return !*end && value > 0 && value <= 65535 ? (int)value : 0;
}

static int options(Agent *agent, int argc, char **argv)
{
    for (int i = 2; i < argc; i++) {
        const char *option = argv[i];
        if (strcmp(option, "--router") == 0)
            continue;
        if (strcmp(option, "--ipv6-report=false") == 0) {
            agent->report_prefixes = false;
            continue;
        }
        if (++i >= argc)
            return -1;
        const char *value = argv[i];
        if (strcmp(option, "--server") == 0)
            agent->server = value;
        else if (strcmp(option, "--config") == 0)
            agent->config = value;
        else if (strcmp(option, "--token") == 0 || strcmp(option, "--claim-token") == 0)
            agent->token = value;
        else if (strcmp(option, "--device-id") == 0)
            agent->id = value;
        else if (strcmp(option, "--interface") == 0)
            agent->interface = value;
        else if (strcmp(option, "--network-id") == 0)
            agent->network = value;
        else if (strcmp(option, "--authorized-keys") == 0)
            agent->keys = value;
        else if (strcmp(option, "--ssh-user") == 0)
            agent->user = value;
        else if (strcmp(option, "--ssh-port") == 0 && (agent->port = number(value)) > 0)
            continue;
        else
            return -1;
    }
    return identifier(agent->interface) && identifier(agent->network) ? 0 : -1;
}

static int lock_state(Agent *agent, bool create)
{
    if (strlen(agent->config) >= sizeof(agent->state))
        return -1;
    strcpy(agent->state, agent->config);
    char *slash = strrchr(agent->state, '/');
    if (slash)
        slash[slash == agent->state ? 1 : 0] = 0;
    else
        strcpy(agent->state, ".");
    if (create && mkdir(agent->state, 0700) != 0 && errno != EEXIST)
        return -1;
    char path[HA_PATH];
    if (state_path(agent, ".openwrt-agent.lock", path) != 0)
        return -1;
    int fd = open(path, O_CREAT | O_CLOEXEC | O_NOFOLLOW | O_RDWR, 0600);
    if (fd >= 0 && flock(fd, LOCK_EX | LOCK_NB) != 0) {
        close(fd);
        return -1;
    }
    return fd;
}

static char *normalize_server(const char *server)
{
    if (strpbrk(server, "\r\n\t @?#"))
        return NULL;
    const char *scheme = strstr(server, "://") ? "" : "http://";
    if (!*scheme && strncmp(server, "https://", 8) && strncmp(server, "http://", 7))
        return NULL;
    size_t length = strlen(server);
    while (length && server[length - 1] == '/')
        length--;
    if (!length || length >= HA_PATH - 8)
        return NULL;
    char *result = malloc(length + strlen(scheme) + 1);
    if (result)
        sprintf(result, "%s%.*s", scheme, (int)length, server);
    return result;
}

static void run_daemon(Agent *agent, json_object *config)
{
    json_object *servers = member(config, "server_urls");
    while (!stopping && !agent->restart) {
        if (time(NULL) >= agent->next_report)
            report(agent);
        if (stream_events(agent) != 0 && !stopping && !agent->restart) {
            const char *current = agent->server;
            size_t count = json_object_is_type(servers, json_type_array) ? json_object_array_length(servers) : 0;
            for (size_t i = 0; i < count && !stopping && !agent->restart; i++) {
                json_object *value = json_object_array_get_idx(servers, i);
                if (!json_object_is_type(value, json_type_string))
                    continue;
                char *alternate = normalize_server(json_object_get_string(value));
                if (alternate && strcmp(current, alternate)) {
                    agent->server = alternate;
                    if (time(NULL) >= agent->next_report)
                        report(agent);
                    stream_events(agent);
                }
                free(alternate);
                agent->server = current;
            }
        }
        if (!stopping && !agent->restart)
            sleep(2);
    }
}

int main(int argc, char **argv)
{
    if (argc < 2)
        return 2;
    const char *command = argv[1];
    if (!strcmp(command, "version") || !strcmp(command, "--version") || !strcmp(command, "-v")) {
        puts(HA_VERSION);
        return 0;
    }
    bool claim = strcmp(command, "claim") == 0;
    bool probe = strcmp(command, "upgrade-probe") == 0;
    Agent agent = {
        .config = setting("HOMEAGENT_DEVICE_CONFIG", "/var/lib/homeagent/device.json"),
        .interface = setting("HOMEAGENT_INTERFACE", "lan"),
        .network = setting("HOMEAGENT_NETWORK_ID", "home"),
        .keys = "/etc/dropbear/authorized_keys",
        .server = setting("HOMEAGENT_SERVER", ""),
        .token = setting(claim ? "HOMEAGENT_CLAIM_TOKEN" : "HOMEAGENT_JOIN_TOKEN", ""),
        .id = "", .user = setting("HOMEAGENT_SSH_USER", ""), .report_prefixes = true,
        .startup_argc = argc, .startup_argv = argv
    };
    if (options(&agent, argc, argv) != 0)
        return 2;
    if (!strcmp(command, "info")) {
        puts("{\"os\":\"linux\",\"arch\":\"" HA_ARCH
             "\",\"agent_version\":\"" HA_VERSION "\"}");
        return 0;
    }
    if (!claim && !probe && strcmp(command, "daemon"))
        return 2;
    if (curl_global_init(CURL_GLOBAL_DEFAULT) != CURLE_OK)
        return 1;
    signal(SIGINT, stop);
    signal(SIGTERM, stop);
    signal(SIGPIPE, SIG_IGN);

    int result = 1;
    int lock = probe ? -1 : lock_state(&agent, claim);
    Buffer raw = {0};
    int config_status = !probe && lock < 0 ? -1 : read_file(agent.config, &raw);
    json_object *config = parse_json(raw.data, raw.length);
    free(raw.data);
    char *server = NULL;
    if (config_status < 0 || (config_status == 0 && !config))
        goto done;
    if (!*agent.server) {
        agent.server = string_value(config, "server_url");
        json_object *urls = member(config, "server_urls");
        json_object *first = json_object_is_type(urls, json_type_array) ?
            json_object_array_get_idx(urls, 0) : NULL;
        if (!*agent.server && json_object_is_type(first, json_type_string))
            agent.server = json_object_get_string(first);
    }
    if (!claim && !*agent.token)
        agent.token = string_value(config, "device_token");
    if (!*agent.id)
        agent.id = string_value(config, "device_id");
    if (!*agent.user)
        agent.user = string_value(config, "ssh_user");
    if (!agent.port)
        agent.port = json_object_get_int(member(config, "ssh_port"));
    if (!*agent.user)
        agent.user = "root";
    if (agent.port <= 0 || agent.port > 65535)
        agent.port = 22;
    server = normalize_server(agent.server);
    if (!server || !*agent.token || strpbrk(agent.token, "\r\n") || (!claim && !identifier(agent.id)))
        goto done;
    agent.server = server;
    if (probe)
        result = probe_facts(&agent);
    else if (claim)
        result = claim_device(&agent) == 0 ? 0 : 1;
    else {
        run_daemon(&agent, config);
        result = 0;
    }
done:
    if (result)
        fputs("homeagent: configuration or claim failed\n", stderr);
    free(server);
    json_object_put(config);
    if (lock >= 0)
        close(lock);
    curl_global_cleanup();
    return result;
}
