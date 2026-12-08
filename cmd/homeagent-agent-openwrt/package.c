#include "agent.h"

#include <stdlib.h>
#include <string.h>
#include <unistd.h>

const char *openwrt_package_arch(void)
{
    const char *expected = !strcmp(HA_ARCH, "mips") ? "mips_24kc" :
                           !strcmp(HA_ARCH, "mipsle") ? "mipsel_24kc" :
                           !strcmp(HA_ARCH, "arm64") ? "aarch64_cortex-a53" : NULL;
    Buffer contents = {0};
    bool matches = false;
    if (expected && read_file("/etc/openwrt_release", &contents) == 0 && contents.data) {
        char single[50], quoted[50];
        snprintf(single, sizeof(single), "DISTRIB_ARCH='%s'", expected);
        snprintf(quoted, sizeof(quoted), "DISTRIB_ARCH=\"%s\"", expected);
        char *rest = NULL;
        for (char *line = strtok_r(contents.data, "\r\n", &rest); line;
             line = strtok_r(NULL, "\r\n", &rest)) {
            if (!strncmp(line, "DISTRIB_ARCH=", 13)) {
                matches = !strcmp(line, single) || !strcmp(line, quoted) || !strcmp(line + 13, expected);
                break;
            }
        }
    }
    free(contents.data);
    return matches ? expected : NULL;
}

static int extract_entry(char *archive, const char *member_name, Buffer *output)
{
    char name[128];
    if (snprintf(name, sizeof(name), "./%s", member_name) >= (int)sizeof(name))
        return -1;
    char *args[] = {"tar", "-xzOf", archive, name, NULL};
    return capture("tar", args, output);
}

static int extract_nested(char *path, const char *archive, const char *member_name, Buffer *output)
{
    Buffer nested = {0};
    char staging[HA_PATH];
    int result = -1;
    if (snprintf(staging, sizeof(staging), "%s.tar.XXXXXX", path) >= (int)sizeof(staging))
        return -1;
    if (extract_entry(path, archive, &nested) != 0)
        goto done;
    int fd = mkstemp(staging);
    if (fd < 0)
        goto done;
    FILE *file = fdopen(fd, "wb");
    bool written = file && fwrite(nested.data, 1, nested.length, file) == nested.length;
    int closed = file ? fclose(file) : close(fd);
    if (written && closed == 0)
        result = extract_entry(staging, member_name, output);
    unlink(staging);
done:
    free(nested.data);
    return result;
}

static bool verify_metadata(char *data, const char *arch, const char *version)
{
    if (!data || version[0] != 'v')
        return false;
    char architecture[64], version_prefix[96];
    if (snprintf(architecture, sizeof(architecture), "Architecture: %s", arch) >= (int)sizeof(architecture) ||
        snprintf(version_prefix, sizeof(version_prefix), "Version: %s-r", version + 1) >= (int)sizeof(version_prefix))
        return false;
    size_t prefix_len = strlen(version_prefix);
    bool valid_package = false, valid_arch = false, valid_version = false;
    char *rest = NULL;
    for (char *line = strtok_r(data, "\n", &rest); line; line = strtok_r(NULL, "\n", &rest)) {
        if (!strncmp(line, "Package:", 8)) {
            if (valid_package || strcmp(line, "Package: homeagent-agent-openwrt"))
                return false;
            valid_package = true;
        } else if (!strncmp(line, "Architecture:", 13)) {
            if (valid_arch || strcmp(line, architecture))
                return false;
            valid_arch = true;
        } else if (!strncmp(line, "Version:", 8)) {
            const char *revision = strlen(line) > prefix_len ? line + prefix_len : "";
            if (valid_version || strncmp(line, version_prefix, prefix_len) || !*revision ||
                strspn(revision, "0123456789") != strlen(revision))
                return false;
            valid_version = true;
        }
    }
    return valid_package && valid_arch && valid_version;
}

int unpack_openwrt_package(char *path, const char *arch, const char *version)
{
    Buffer control = {0}, executable = {0};
    int result = -1;
    if (extract_nested(path, "control.tar.gz", "control", &control) == 0 &&
        verify_metadata(control.data, arch, version) &&
        extract_nested(path, "data.tar.gz", "usr/sbin/homeagent-agent-openwrt", &executable) == 0 &&
        executable.length > 0)
        result = atomic_write(path, executable.data, executable.length, 0755);
    free(control.data);
    free(executable.data);
    return result;
}
