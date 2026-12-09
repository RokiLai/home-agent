#ifndef HOMEAGENT_OPENWRT_AGENT_H
#define HOMEAGENT_OPENWRT_AGENT_H

#include <curl/curl.h>
#include <json-c/json.h>
#include <signal.h>
#include <stdbool.h>
#include <stdio.h>
#include <time.h>
#include <sys/types.h>

#define HA_LIMIT (256 * 1024)
#define HA_PATH 4096

typedef struct {
    char *data;
    size_t length;
} Buffer;

typedef struct {
    const char *config;
    const char *interface;
    const char *network;
    const char *keys;
    const char *server;
    const char *token;
    const char *id;
    const char *user;
    int port;
    bool report_prefixes;
    bool restart;
    int startup_argc;
    char **startup_argv;
    char state[HA_PATH];
    time_t next_report;
} Agent;

extern volatile sig_atomic_t stopping;

json_object *member(json_object *object, const char *key);
const char *string_value(json_object *object, const char *key);
void set_string(json_object *object, const char *key, const char *value);
json_object *parse_json(const char *data, size_t length);
bool append(Buffer *out, const char *data, size_t length);
int read_file(const char *path, Buffer *out);
int atomic_write(const char *path, const char *data, size_t length, mode_t mode);
int state_path(const Agent *agent, const char *name, char path[HA_PATH]);
int capture(const char *program, char *const args[], Buffer *out);
int timestamp(time_t instant, char out[32]);
CURL *request(const char *url, long timeout);
long exchange(const Agent *agent, const char *method, const char *endpoint,
              json_object *payload, Buffer *out);
int endpoint(const Agent *agent, const char *operation, char out[HA_PATH]);

json_object *facts(const Agent *agent);
json_object *runtime_facts(const Agent *agent);
void report(Agent *agent);
int probe_facts(const Agent *agent);
const char *openwrt_package_arch(void);
int unpack_openwrt_package(char *path, const char *arch, const char *version);
int stream_events(Agent *agent);
int handle_event(Agent *agent, const char *event, const char *id, const char *data);
int install_keys(const Agent *agent, json_object *keys);
int claim_device(Agent *agent);
int upgrade_binary(const Agent *agent, json_object *payload);
int retry_ack(Agent *agent);
int event_cursor_path(const Agent *agent, char path[HA_PATH]);

#endif
