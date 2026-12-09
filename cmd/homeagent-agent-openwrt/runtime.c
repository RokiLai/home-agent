#include "agent.h"

#include <errno.h>
#include <inttypes.h>
#include <limits.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/statvfs.h>
#include <unistd.h>

static void decode_mount_path(const char *src, char *dst, size_t cap)
{
    size_t out = 0;
    while (*src && out + 1 < cap) {
        if (src[0] == '\\' && src[1] && src[2] && src[3]) {
            char ch = 0;
            if (!strncmp(src + 1, "040", 3))
                ch = ' ';
            else if (!strncmp(src + 1, "011", 3))
                ch = '\t';
            else if (!strncmp(src + 1, "012", 3))
                ch = '\n';
            else if (!strncmp(src + 1, "134", 3))
                ch = '\\';
            if (ch) {
                dst[out++] = ch;
                src += 4;
                continue;
            }
        }
        dst[out++] = *src++;
    }
    while (out > 1 && dst[out - 1] == '/')
        out--;
    dst[out] = 0;
}

static bool has_rw_option(const char *options)
{
    const char *p = options;
    while (*p) {
        const char *comma = strchr(p, ',');
        size_t len = comma ? (size_t)(comma - p) : strlen(p);
        if (len == 2 && p[0] == 'r' && p[1] == 'w')
            return true;
        if (!comma)
            break;
        p = comma + 1;
    }
    return false;
}

static bool path_within_mount(const char *path, const char *mount)
{
    if (!strcmp(mount, "/"))
        return path[0] == '/';
    size_t len = strlen(mount);
    return !strncmp(path, mount, len) && (path[len] == 0 || path[len] == '/');
}

static void resolve_managed_dir(const Agent *agent, char out[HA_PATH])
{
    char candidate[HA_PATH];
    if (agent->state[0]) {
        snprintf(candidate, sizeof(candidate), "%s", agent->state);
    } else if (agent->config && *agent->config) {
        snprintf(candidate, sizeof(candidate), "%s", agent->config);
        char *slash = strrchr(candidate, '/');
        if (slash)
            slash[slash == candidate ? 1 : 0] = 0;
        else
            strcpy(candidate, ".");
    } else {
        strcpy(candidate, "/");
    }
    char resolved[PATH_MAX];
    if (realpath(candidate, resolved) && strlen(resolved) < HA_PATH)
        strcpy(out, resolved);
    else if (candidate[0] == '/')
        strcpy(out, candidate);
    else
        strcpy(out, "/");
}

static bool select_rw_mount(const char *managed, char out[HA_PATH])
{
    Buffer info = {0};
    if (read_file("/proc/self/mountinfo", &info) != 0 || !info.data) {
        free(info.data);
        return false;
    }
    size_t best_len = 0;
    bool found = false;
    char *save_line = NULL;
    for (char *line = strtok_r(info.data, "\n", &save_line); line; line = strtok_r(NULL, "\n", &save_line)) {
        char *fields[6] = {0};
        int count = 0;
        char *save_tok = NULL;
        for (char *tok = strtok_r(line, " \t", &save_tok); tok && count < 6; tok = strtok_r(NULL, " \t", &save_tok))
            fields[count++] = tok;
        if (count < 6 || !has_rw_option(fields[5]))
            continue;
        char mount[HA_PATH];
        decode_mount_path(fields[4], mount, sizeof(mount));
        size_t len = strlen(mount);
        if (path_within_mount(managed, mount) && (!found || len > best_len)) {
            strcpy(out, mount);
            best_len = len;
            found = true;
        }
    }
    free(info.data);
    return found;
}

static void populate_memory(json_object *rt)
{
    Buffer buf = {0};
    if (read_file("/proc/meminfo", &buf) != 0 || !buf.data) {
        free(buf.data);
        return;
    }
    uint64_t total = 0, avail = 0, mem_free = 0, buffers = 0, cached = 0;
    bool has_total = false, has_avail = false, has_free = false;
    char *save = NULL;
    for (char *line = strtok_r(buf.data, "\n", &save); line; line = strtok_r(NULL, "\n", &save)) {
        uint64_t kb = 0;
        if (sscanf(line, "MemTotal: %" SCNu64, &kb) == 1 && kb <= UINT64_MAX / 1024ULL) {
            total = kb * 1024ULL;
            has_total = true;
        } else if (sscanf(line, "MemAvailable: %" SCNu64, &kb) == 1 && kb <= UINT64_MAX / 1024ULL) {
            avail = kb * 1024ULL;
            has_avail = true;
        } else if (sscanf(line, "MemFree: %" SCNu64, &kb) == 1 && kb <= UINT64_MAX / 1024ULL) {
            mem_free = kb * 1024ULL;
            has_free = true;
        } else if (sscanf(line, "Buffers: %" SCNu64, &kb) == 1 && kb <= UINT64_MAX / 1024ULL) {
            buffers = kb * 1024ULL;
        } else if (sscanf(line, "Cached: %" SCNu64, &kb) == 1 && kb <= UINT64_MAX / 1024ULL) {
            cached = kb * 1024ULL;
        }
    }
    free(buf.data);
    if (has_total && total > 0) {
        if (!has_avail && has_free)
            avail = mem_free + buffers + cached;
        if (avail > total)
            avail = total;
        json_object_object_add(rt, "memory_total_bytes", json_object_new_uint64(total));
        json_object_object_add(rt, "memory_available_bytes", json_object_new_uint64(avail));
    }
}

static void populate_disk(const Agent *agent, json_object *rt)
{
    char managed[HA_PATH], mount[HA_PATH];
    resolve_managed_dir(agent, managed);
    if (!select_rw_mount(managed, mount))
        strcpy(mount, managed);
    struct statvfs st;
    if (statvfs(mount, &st) != 0 || (st.f_flag & ST_RDONLY))
        return;
    uint64_t frsize = st.f_frsize ? (uint64_t)st.f_frsize : (uint64_t)st.f_bsize;
    if (!frsize || !st.f_blocks || (uint64_t)st.f_blocks > UINT64_MAX / frsize)
        return;
    uint64_t total = (uint64_t)st.f_blocks * frsize;
    uint64_t avail = (uint64_t)st.f_bavail <= (uint64_t)st.f_blocks ? (uint64_t)st.f_bavail * frsize : total;
    if (avail > total)
        avail = total;
    set_string(rt, "disk_mount", mount);
    json_object_object_add(rt, "disk_total_bytes", json_object_new_uint64(total));
    json_object_object_add(rt, "disk_available_bytes", json_object_new_uint64(avail));
}

json_object *runtime_facts(const Agent *agent)
{
    char observed[32];
    if (timestamp(time(NULL), observed) != 0)
        return NULL;
    json_object *rt = json_object_new_object();
    if (!rt)
        return NULL;
    set_string(rt, "observed_at", observed);

    long cpus = sysconf(_SC_NPROCESSORS_ONLN);
    if (cpus > 0 && cpus <= INT_MAX)
        json_object_object_add(rt, "logical_cpu_count", json_object_new_int((int)cpus));

    Buffer buf = {0};
    if (read_file("/proc/uptime", &buf) == 0 && buf.data) {
        char *end = NULL;
        errno = 0;
        double up = strtod(buf.data, &end);
        if (errno == 0 && end != buf.data && up >= 1.0 && up < 1e15 && up == up)
            json_object_object_add(rt, "uptime_seconds", json_object_new_int64((int64_t)up));
    }
    free(buf.data);

    Buffer load_buf = {0};
    if (read_file("/proc/loadavg", &load_buf) == 0 && load_buf.data) {
        char *end = NULL;
        errno = 0;
        double load = strtod(load_buf.data, &end);
        if (errno == 0 && end != load_buf.data && load >= 0.0 && load < 1e9 && load == load)
            json_object_object_add(rt, "load_1", json_object_new_double(load));
    }
    free(load_buf.data);

    populate_memory(rt);
    populate_disk(agent, rt);
    return rt;
}
