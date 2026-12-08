#include "agent.h"

#include <errno.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static int send_ack(Agent *agent, json_object *ack)
{
    char path[HA_PATH];
    if (endpoint(agent, "ack", path) != 0)
        return -1;
    long status = exchange(agent, "POST", path, ack, NULL);
    return status == 200 || status == 202 ? 0 : -1;
}

static int write_json(const char *path, json_object *object)
{
    const char *body = json_object_to_json_string_ext(object, JSON_C_TO_STRING_PLAIN);
    return atomic_write(path, body, strlen(body), 0600);
}

static int command_path(const Agent *agent, char path[HA_PATH])
{
    char name[240];
    snprintf(name, sizeof(name), "command.%s.json", agent->id);
    return state_path(agent, name, path);
}

int event_cursor_path(const Agent *agent, char path[HA_PATH])
{
    char name[230];
    snprintf(name, sizeof(name), "event-cursor.%s", agent->id);
    return state_path(agent, name, path);
}

static int complete(Agent *agent, const char *path, json_object *ack)
{
    const char *id = string_value(ack, "command_id");
    char cursor[HA_PATH];
    if (send_ack(agent, ack) != 0)
        return -1;
    if (*id && (event_cursor_path(agent, cursor) != 0 ||
                atomic_write(cursor, id, strlen(id), 0600) != 0))
        return -1;
    return unlink(path) == 0 || errno == ENOENT ? 0 : -1;
}

int retry_ack(Agent *agent)
{
    char path[HA_PATH];
    if (command_path(agent, path) != 0)
        return -1;
    Buffer stored = {0};
    int read = read_file(path, &stored);
    if (read == 1)
        return 0;
    json_object *record = parse_json(stored.data, stored.length);
    free(stored.data);
    if (read != 0 || !record) {
        json_object_put(record);
        return -1;
    }
    json_object *ack = member(record, "ack");
    int result = ack ? complete(agent, path, ack) :
        handle_event(agent, string_value(record, "event"), string_value(record, "id"),
                     string_value(record, "data"));
    json_object_put(record);
    return result;
}

static json_object *ack_for(const char *module, const char *id)
{
    json_object *ack = json_object_new_object();
    set_string(ack, "module", module);
    set_string(ack, "agent_version", HA_VERSION);
    if (*id) {
        set_string(ack, "command_id", id);
        set_string(ack, "ack_mode", "two_phase");
        json_object_object_add(ack, "protocol", json_object_new_int(1));
    }
    return ack;
}

static const char *target_version(json_object *payload)
{
    const char *version = string_value(payload, "target_version");
    return *version ? version : string_value(payload, "version");
}

static int apply_upgrade(Agent *agent, json_object *payload, json_object *ack,
                         json_object *record, bool recovering)
{
    const char *previous = string_value(record, "previous_version");
    const char *target = target_version(payload);
    int upgraded = recovering && strcmp(previous, target) && !strcmp(HA_VERSION, target) ?
        1 : upgrade_binary(agent, payload);
    if (upgraded < 0)
        return -1;
    json_object *result = json_object_new_object();
    set_string(result, "previous_version", previous);
    set_string(result, "target_version", target);
    json_object_object_add(result, "binary_replaced", json_object_new_boolean(upgraded > 0));
    json_object_object_add(result, "restart_scheduled", json_object_new_boolean(upgraded > 0));
    json_object_object_add(ack, "result", result);
    if (upgraded > 0 && !strcmp(previous, HA_VERSION))
        agent->restart = true;
    return 0;
}

int handle_event(Agent *agent, const char *event, const char *id, const char *data)
{
    if (!strcmp(event, "ping"))
        return 0;
    const char *module;
    bool keys = !strcmp(event, "key_sync");
    bool upgrade = !strcmp(event, "upgrade");
    if (keys)
        module = "ssh_keys";
    else if (upgrade)
        module = "upgrade";
    else if (!strncmp(event, "github_credentials_", 19))
        module = "github_credentials";
    else if (!strcmp(event, "shutdown") || !strcmp(event, "upgrade_v2"))
        module = !strcmp(event, "shutdown") ? "shutdown" : "upgrade";
    else
        return 0;

    char path[HA_PATH];
    if (command_path(agent, path) != 0)
        return -1;
    json_object *payload = parse_json(data, strlen(data));
    Buffer saved = {0};
    int stored = read_file(path, &saved);
    json_object *record = stored == 0 ? parse_json(saved.data, saved.length) : NULL;
    free(saved.data);
    int result = -1;
    if (stored < 0 || (stored == 0 && !record))
        goto done;

    bool recovering = record != NULL;
    if (recovering) {
        if (strcmp(id, string_value(record, "id")) || strcmp(event, string_value(record, "event")) ||
            strcmp(data, string_value(record, "data")))
            goto done;
        if (member(record, "ack")) {
            result = complete(agent, path, member(record, "ack"));
            goto done;
        }
    } else {
        record = json_object_new_object();
        set_string(record, "id", id);
        set_string(record, "event", event);
        set_string(record, "data", data);
        set_string(record, "previous_version", HA_VERSION);
        if (write_json(path, record) != 0)
            goto done;
    }

    json_object *ack = ack_for(module, id);
    if (*id) {
        set_string(ack, "status", "accepted");
        send_ack(agent, ack);
    }
    int operation = -1;
    if (payload && keys) {
        operation = install_keys(agent, member(payload, "keys"));
        set_string(ack, "applied_hash", string_value(payload, "hash"));
        json_object_object_add(ack, "applied_version",
                               json_object_new_int64(json_object_get_int64(member(payload, "version"))));
    }
    if (payload && upgrade)
        operation = apply_upgrade(agent, payload, ack, record, recovering);
    set_string(ack, "status", *id ? (operation ? "failed" : "succeeded") :
               (operation ? "error" : upgrade && agent->restart ? "upgraded" : "synced"));
    if (operation != 0)
        set_string(ack, "error_message", keys || upgrade ? "operation failed" : "unsupported on OpenWrt C agent");
    json_object_object_add(record, "ack", ack);
    if (write_json(path, record) == 0)
        result = complete(agent, path, ack);
done:
    json_object_put(record);
    json_object_put(payload);
    return result;
}
