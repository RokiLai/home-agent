#include "agent.h"

#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static int public_key(const Agent *agent, Buffer *out)
{
    char path[HA_PATH];
    if (state_path(agent, "device_ed25519.dropbear", path) != 0)
        return -1;
    if (access(path, F_OK) != 0) {
        char *generate[] = {"dropbearkey", "-t", "ed25519", "-f", path, NULL};
        Buffer output = {0};
        int result = capture("dropbearkey", generate, &output);
        free(output.data);
        if (result != 0)
            return -1;
    }
    char *inspect[] = {"dropbearkey", "-y", "-f", path, NULL};
    Buffer output = {0};
    int result = capture("dropbearkey", inspect, &output);
    if (result == 0) {
        char *line = output.data;
        while (line && strncmp(line, "ssh-ed25519 ", 12)) {
            line = strchr(line, '\n');
            if (line)
                line++;
        }
        result = line && append(out, line, strcspn(line, "\r\n")) ? 0 : -1;
    }
    free(output.data);
    return result;
}

int claim_device(Agent *agent)
{
    Buffer key = {0}, response = {0};
    if (public_key(agent, &key) != 0) {
        free(key.data);
        return -1;
    }
    json_object *body = json_object_new_object();
    json_object *device = facts(agent);
    set_string(device, "public_key", key.data);
    free(key.data);
    json_object_object_add(body, "device", device);
    long status = exchange(agent, "POST", "/api/v1/devices/claim", body, &response);
    json_object_put(body);
    json_object *reply = status == 200 ? parse_json(response.data, response.length) : NULL;
    free(response.data);
    const char *id = string_value(reply, "device_id");
    const char *token = string_value(reply, "device_token");
    if (!json_object_get_boolean(member(reply, "success")) || !*id || !*token) {
        json_object_put(reply);
        return -1;
    }
    json_object *config = json_object_new_object();
    set_string(config, "server_url", agent->server);
    set_string(config, "device_id", id);
    set_string(config, "device_token", token);
    set_string(config, "ssh_user", agent->user);
    json_object_object_add(config, "ssh_port", json_object_new_int(agent->port));
    const char *encoded = json_object_to_json_string_ext(config, JSON_C_TO_STRING_PLAIN);
    int result = atomic_write(agent->config, encoded, strlen(encoded), 0600);
    const char *admin = string_value(reply, "admin_public_key");
    if (result == 0 && *admin) {
        json_object *keys = json_object_new_array();
        json_object *entry = json_object_new_object();
        set_string(entry, "device_id", "homeagent-admin");
        set_string(entry, "public_key", admin);
        json_object_array_add(keys, entry);
        if (install_keys(agent, keys) != 0)
            fputs("homeagent: failed to install admin key\n", stderr);
        json_object_put(keys);
    }
    json_object_put(config);
    json_object_put(reply);
    return result;
}
