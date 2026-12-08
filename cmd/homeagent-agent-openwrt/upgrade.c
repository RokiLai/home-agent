#include "agent.h"

#include <fcntl.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

#define MAX_UPGRADE (32U * 1024U * 1024U)

typedef struct {
    FILE *file;
    size_t written;
} Download;

static size_t download_bytes(char *data, size_t size, size_t count, void *context)
{
    Download *download = context;
    size_t length = size * count;
    if (length > MAX_UPGRADE - download->written)
        return 0;
    size_t written = fwrite(data, 1, length, download->file);
    download->written += written;
    return written;
}

static bool download_binary(const char *url, FILE *file)
{
    CURL *curl = request(url, 120);
    if (!curl)
        return false;
    Download download = {.file = file};
    curl_easy_setopt(curl, CURLOPT_FOLLOWLOCATION, 1L);
    curl_easy_setopt(curl, CURLOPT_MAXREDIRS, 5L);
    curl_easy_setopt(curl, CURLOPT_REDIR_PROTOCOLS_STR, "https");
    curl_easy_setopt(curl, CURLOPT_ACCEPT_ENCODING, "");
    curl_easy_setopt(curl, CURLOPT_WRITEFUNCTION, download_bytes);
    curl_easy_setopt(curl, CURLOPT_WRITEDATA, &download);
    long status = 0;
    CURLcode result = curl_easy_perform(curl);
    curl_easy_getinfo(curl, CURLINFO_RESPONSE_CODE, &status);
    curl_easy_cleanup(curl);
    return result == CURLE_OK && status == 200 && download.written > 0;
}

static bool verify_checksum(char *path, const char *sha)
{
    char *args[] = {"sha256sum", path, NULL};
    Buffer output = {0};
    bool matched = capture("sha256sum", args, &output) == 0 && output.length > 64 &&
        output.data[64] == ' ' && strncasecmp(output.data, sha, 64) == 0;
    free(output.data);
    return matched;
}

static bool verify_identity(char *path, const char *version)
{
    char *args[] = {path, "info", NULL};
    Buffer output = {0};
    json_object *identity = capture(path, args, &output) == 0 ?
        parse_json(output.data, output.length) : NULL;
    free(output.data);
    bool valid = !strcmp(string_value(identity, "agent_version"), version) &&
        !strcmp(string_value(identity, "os"), "linux") && !strcmp(string_value(identity, "arch"), HA_ARCH);
    json_object_put(identity);
    return valid;
}

static bool candidate_reports(const Agent *agent, char *binary)
{
    char **args = calloc((size_t)agent->startup_argc + 1, sizeof(*args));
    if (!args)
        return false;
    memcpy(args, agent->startup_argv, (size_t)agent->startup_argc * sizeof(*args));
    args[0] = binary;
    args[1] = "upgrade-probe";
    Buffer output = {0};
    bool result = capture(binary, args, &output) == 0;
    free(output.data);
    free(args);
    return result;
}

int upgrade_binary(const Agent *agent, json_object *payload)
{
    const char *target = string_value(payload, "target_version");
    if (!*target)
        target = string_value(payload, "version");
    if (!*target)
        return -1;
    if (!strcmp(target, HA_VERSION) && !json_object_get_boolean(member(payload, "force")))
        return 0;
    const char *package_arch = string_value(payload, "openwrt_package_arch");
    const char *local_arch = openwrt_package_arch();
    if ((local_arch && strcmp(local_arch, package_arch)) || (!local_arch && *package_arch))
        return -1;
    const char *sha = string_value(payload, "sha256");
    const char *source = string_value(payload, "url");
    if (strlen(sha) != 64 || strspn(sha, "0123456789abcdefABCDEF") != 64 || !*source)
        return -1;
    char url[HA_PATH], binary[HA_PATH], staging[HA_PATH], backup[HA_PATH], parent[HA_PATH];
    int url_length = *source == '/' && source[1] != '/' ?
        snprintf(url, sizeof(url), "%s%s", agent->server, source) :
        snprintf(url, sizeof(url), "%s", source);
    ssize_t length = readlink("/proc/self/exe", binary, sizeof(binary) - 1);
    if (url_length >= (int)sizeof(url) || length < 1 || length >= (ssize_t)sizeof(binary) - 1)
        return -1;
    binary[length] = 0;
    if (snprintf(staging, sizeof(staging), "%s.openwrt.XXXXXX", binary) >= (int)sizeof(staging) ||
        snprintf(backup, sizeof(backup), "%s.old", binary) >= (int)sizeof(backup))
        return -1;
    strcpy(parent, binary);
    char *slash = strrchr(parent, '/');
    if (!slash)
        return -1;
    slash[slash == parent ? 1 : 0] = 0;
    int directory = open(parent, O_RDONLY | O_DIRECTORY | O_CLOEXEC);
    if (directory < 0)
        return -1;
    int fd = mkstemp(staging);
    if (fd < 0) {
        close(directory);
        return -1;
    }
    FILE *file = fdopen(fd, "wb");
    bool downloaded = file && download_binary(url, file) && fflush(file) == 0 &&
        fchmod(fd, 0755) == 0 && fsync(fd) == 0;
    int closed = file ? fclose(file) : close(fd);
    int result = -1;
    if (downloaded && closed == 0 && verify_checksum(staging, sha) &&
        (!*package_arch || unpack_openwrt_package(staging, package_arch, target) == 0) &&
        verify_identity(staging, target) && (!*package_arch || candidate_reports(agent, staging))) {
        if ((unlink(backup) == 0 || access(backup, F_OK) != 0) &&
            link(binary, backup) == 0 && fsync(directory) == 0 &&
            rename(staging, binary) == 0) {
            if (fsync(directory) == 0)
                result = 1;
            else {
                if (rename(backup, binary) == 0)
                    fsync(directory);
                else
                    fputs("homeagent: failed to restore the previous binary\n", stderr);
            }
        }
    }
    unlink(staging);
    close(directory);
    return result;
}
