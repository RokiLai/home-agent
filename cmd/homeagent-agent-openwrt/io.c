#include "agent.h"

#include <errno.h>
#include <fcntl.h>
#include <poll.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/wait.h>
#include <unistd.h>

json_object *member(json_object *object, const char *key)
{
    json_object *value = NULL;
    json_object_object_get_ex(object, key, &value);
    return value;
}

const char *string_value(json_object *object, const char *key)
{
    json_object *value = member(object, key);
    return json_object_is_type(value, json_type_string) ? json_object_get_string(value) : "";
}

void set_string(json_object *object, const char *key, const char *value)
{
    json_object_object_add(object, key, json_object_new_string(value));
}

json_object *parse_json(const char *data, size_t length)
{
    if (!data || !length || length > HA_LIMIT || memchr(data, 0, length))
        return NULL;
    json_tokener *parser = json_tokener_new();
    if (!parser)
        return NULL;
    json_tokener_set_flags(parser, JSON_TOKENER_STRICT);
    json_object *result = json_tokener_parse_ex(parser, data, (int)length + 1);
    if (json_tokener_get_error(parser) != json_tokener_success ||
        !json_object_is_type(result, json_type_object)) {
        json_object_put(result);
        result = NULL;
    }
    json_tokener_free(parser);
    return result;
}

bool append(Buffer *out, const char *data, size_t length)
{
    if (length > HA_LIMIT - out->length)
        return false;
    char *next = realloc(out->data, out->length + length + 1);
    if (!next)
        return false;
    memcpy(next + out->length, data, length);
    out->length += length;
    next[out->length] = 0;
    out->data = next;
    return true;
}

int read_file(const char *path, Buffer *out)
{
    int fd = open(path, O_RDONLY | O_CLOEXEC);
    if (fd < 0)
        return errno == ENOENT ? 1 : -1;
    int result = 0;
    char bytes[4096];
    ssize_t count;
    while ((count = read(fd, bytes, sizeof(bytes))) != 0) {
        if (count < 0 && errno == EINTR)
            continue;
        if (count < 0 || !append(out, bytes, (size_t)count)) {
            result = -1;
            break;
        }
    }
    return close(fd) == 0 ? result : -1;
}

int atomic_write(const char *path, const char *data, size_t length, mode_t mode)
{
    char temp[HA_PATH], parent[HA_PATH];
    if (snprintf(temp, sizeof(temp), "%s.XXXXXX", path) >= (int)sizeof(temp))
        return -1;
    strcpy(parent, path);
    char *slash = strrchr(parent, '/');
    if (slash)
        slash[slash == parent ? 1 : 0] = 0;
    int directory = open(slash ? parent : ".", O_RDONLY | O_DIRECTORY);
    if (directory < 0)
        return -1;
    int fd = mkstemp(temp);
    if (fd < 0) {
        close(directory);
        return -1;
    }
    FILE *file = fdopen(fd, "w");
    bool ok = file && fwrite(data, 1, length, file) == length &&
              fflush(file) == 0 && fchmod(fd, mode) == 0 && fsync(fd) == 0;
    int closed = file ? fclose(file) : close(fd);
    int result = ok && closed == 0 && rename(temp, path) == 0 ? fsync(directory) : -1;
    if (result != 0)
        unlink(temp);
    close(directory);
    return result;
}

int state_path(const Agent *agent, const char *name, char path[HA_PATH])
{
    return snprintf(path, HA_PATH, "%s/%s", agent->state, name) < HA_PATH ? 0 : -1;
}

static int64_t monotonic_ms(void)
{
    struct timespec now;
    if (clock_gettime(CLOCK_MONOTONIC, &now) != 0)
        return -1;
    return (int64_t)now.tv_sec * 1000 + now.tv_nsec / 1000000;
}

static bool capture_output(int fd, Buffer *out, int64_t deadline)
{
    struct pollfd input = {.fd = fd, .events = POLLIN};
    char bytes[4096];
    while (!stopping) {
        int64_t now = monotonic_ms();
        if (now < 0 || now >= deadline)
            break;
        int ready = poll(&input, 1, (int)(deadline - now));
        if (ready < 0 && errno == EINTR)
            continue;
        if (ready <= 0)
            break;
        ssize_t got = read(fd, bytes, sizeof(bytes));
        if (got == 0)
            return true;
        if (got < 0 && errno == EINTR)
            continue;
        if (got < 0 || !append(out, bytes, (size_t)got))
            break;
    }
    return false;
}

int capture(const char *program, char *const args[], Buffer *out)
{
    int pipes[2];
    if (pipe(pipes) != 0)
        return -1;
    pid_t child = fork();
    if (child == 0) {
        close(pipes[0]);
        if (dup2(pipes[1], STDOUT_FILENO) < 0)
            _exit(126);
        close(pipes[1]);
        execvp(program, args);
        _exit(127);
    }
    close(pipes[1]);
    if (child < 0) {
        close(pipes[0]);
        return -1;
    }
    int64_t now = monotonic_ms(), deadline = now + 8000;
    bool complete = now >= 0 && capture_output(pipes[0], out, deadline);
    close(pipes[0]);
    int status;
    while (complete && !stopping && (now = monotonic_ms()) >= 0 && now < deadline) {
        pid_t waited = waitpid(child, &status, WNOHANG);
        if (waited == child)
            return WIFEXITED(status) && WEXITSTATUS(status) == 0 ? 0 : -1;
        if (waited < 0 && errno != EINTR)
            return -1;
        poll(NULL, 0, 10);
    }
    kill(child, SIGKILL);
    while (waitpid(child, &status, 0) < 0 && errno == EINTR)
        continue;
    return -1;
}

int timestamp(time_t instant, char out[32])
{
    struct tm utc;
    return gmtime_r(&instant, &utc) && strftime(out, 32, "%Y-%m-%dT%H:%M:%SZ", &utc) ? 0 : -1;
}

CURL *request(const char *url, long timeout)
{
    CURL *curl = curl_easy_init();
    if (!curl)
        return NULL;
    if (curl_easy_setopt(curl, CURLOPT_URL, url) != CURLE_OK ||
        curl_easy_setopt(curl, CURLOPT_PROTOCOLS_STR, "http,https") != CURLE_OK) {
        curl_easy_cleanup(curl);
        return NULL;
    }
    const char *bundle = getenv("SSL_CERT_FILE");
    if (bundle && *bundle)
        curl_easy_setopt(curl, CURLOPT_CAINFO, bundle);
    curl_easy_setopt(curl, CURLOPT_NOSIGNAL, 1L);
    curl_easy_setopt(curl, CURLOPT_CONNECTTIMEOUT, 8L);
    curl_easy_setopt(curl, CURLOPT_TIMEOUT, timeout);
    curl_easy_setopt(curl, CURLOPT_FAILONERROR, 0L);
    return curl;
}

static size_t receive(char *data, size_t size, size_t count, void *context)
{
    size_t length = size * count;
    return append(context, data, length) ? length : 0;
}

long exchange(const Agent *agent, const char *method, const char *path,
              json_object *payload, Buffer *out)
{
    char url[HA_PATH];
    if (snprintf(url, sizeof(url), "%s%s", agent->server, path) >= (int)sizeof(url))
        return -1;
    CURL *curl = request(url, 15L);
    if (!curl)
        return -1;
    struct curl_slist *headers = curl_slist_append(NULL, "Content-Type: application/json");
    if (!headers) {
        curl_easy_cleanup(curl);
        return -1;
    }
    curl_easy_setopt(curl, CURLOPT_HTTPHEADER, headers);
    curl_easy_setopt(curl, CURLOPT_HTTPAUTH, (long)CURLAUTH_BEARER);
    curl_easy_setopt(curl, CURLOPT_XOAUTH2_BEARER, agent->token);
    curl_easy_setopt(curl, CURLOPT_CUSTOMREQUEST, method);
    if (payload)
        curl_easy_setopt(curl, CURLOPT_POSTFIELDS, json_object_to_json_string_ext(payload, JSON_C_TO_STRING_PLAIN));
    Buffer discard = {0};
    curl_easy_setopt(curl, CURLOPT_WRITEFUNCTION, receive);
    curl_easy_setopt(curl, CURLOPT_WRITEDATA, out ? out : &discard);
    long status = -1;
    CURLcode result = curl_easy_perform(curl);
    if (result == CURLE_OK)
        curl_easy_getinfo(curl, CURLINFO_RESPONSE_CODE, &status);
    else
        fprintf(stderr, "homeagent: request failed (%s)\n", curl_easy_strerror(result));
    free(discard.data);
    curl_slist_free_all(headers);
    curl_easy_cleanup(curl);
    return status;
}

int endpoint(const Agent *agent, const char *operation, char out[HA_PATH])
{
    return snprintf(out, HA_PATH, "/api/v1/devices/%s/%s", agent->id, operation) < HA_PATH ? 0 : -1;
}
