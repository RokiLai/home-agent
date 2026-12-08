#include "agent.h"

#include <ctype.h>
#include <stdlib.h>
#include <string.h>

#define BEGIN "# BEGIN HOMEAGENT MANAGED"
#define END "# END HOMEAGENT MANAGED"

static bool line_is(const char *line, size_t length, const char *marker)
{
    if (length && line[length - 1] == '\r')
        length--;
    return length == strlen(marker) && !memcmp(line, marker, length);
}

static int retained_keys(Buffer *old, size_t *start, size_t *end)
{
    bool started = false, finished = false;
    *start = *end = old->length;
    for (size_t i = 0; i < old->length;) {
        const char *line = old->data + i;
        const char *newline = memchr(line, '\n', old->length - i);
        size_t length = newline ? (size_t)(newline - line) : old->length - i;
        if (line_is(line, length, BEGIN)) {
            if (started)
                return -1;
            started = true;
            *start = i;
        }
        i += length + (newline != NULL);
        if (line_is(line, length, END)) {
            if (!started || finished)
                return -1;
            finished = true;
            *end = i;
        }
    }
    return started == finished ? 0 : -1;
}

static bool managed_entry(json_object *key, Buffer *result, json_object *seen)
{
    const char *raw = string_value(key, "public_key");
    json_object *source = member(key, "public_key");
    if (!*raw || strlen(raw) != (size_t)json_object_get_string_len(source) || strpbrk(raw, "\r\n"))
        return false;
    size_t algorithm_length = strcspn(raw, " \t");
    const char *algorithms[] = {"ssh-ed25519", "ssh-rsa", "ecdsa-sha2-nistp256",
                                "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521"};
    bool allowed = false;
    for (size_t i = 0; i < sizeof(algorithms) / sizeof(*algorithms); i++)
        if (strlen(algorithms[i]) == algorithm_length && !memcmp(raw, algorithms[i], algorithm_length))
            allowed = true;
    const char *encoded = raw + algorithm_length;
    encoded += strspn(encoded, " \t");
    size_t length = strcspn(encoded, " \t");
    size_t body = strspn(encoded, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/");
    if (!allowed || !length || length > 16384 || length % 4 || body > length || length - body > 2 ||
        strspn(encoded + body, "=") != length - body)
        return false;
    char *identity = strndup(encoded, length);
    if (!identity)
        return false;
    bool duplicate = member(seen, identity) != NULL;
    if (!duplicate)
        json_object_object_add(seen, identity, json_object_new_boolean(true));
    free(identity);
    if (duplicate)
        return true;
    if (!append(result, raw, algorithm_length) || !append(result, " ", 1) ||
        !append(result, encoded, length) || !append(result, " ", 1))
        return false;

    const unsigned char *comment = (const unsigned char *)string_value(key, "device_id");
    for (; *comment; comment++) {
        char safe = isalnum(*comment) || *comment == '-' || *comment == '_' ? (char)*comment : '-';
        if (!append(result, &safe, 1))
            return false;
    }
    return append(result, "\n", 1);
}

int install_keys(const Agent *agent, json_object *keys)
{
    if (!json_object_is_type(keys, json_type_array))
        return -1;
    Buffer old = {0}, updated = {0};
    int result = -1;
    size_t start, end;
    if (read_file(agent->keys, &old) < 0 || retained_keys(&old, &start, &end) != 0)
        goto done;
    if (start && (!append(&updated, old.data, start) ||
                  (old.data[start - 1] != '\n' && !append(&updated, "\n", 1))))
        goto done;
    if (!append(&updated, BEGIN "\n", sizeof(BEGIN "\n") - 1))
        goto done;
    json_object *seen = json_object_new_object();
    bool valid = true;
    for (size_t i = 0; i < json_object_array_length(keys) && valid; i++)
        valid = managed_entry(json_object_array_get_idx(keys, i), &updated, seen);
    json_object_put(seen);
    if (!valid || !append(&updated, END "\n", sizeof(END "\n") - 1) ||
        (end < old.length && !append(&updated, old.data + end, old.length - end)))
        goto done;
    result = atomic_write(agent->keys, updated.data, updated.length, 0600);
done:
    free(old.data);
    free(updated.data);
    return result;
}
