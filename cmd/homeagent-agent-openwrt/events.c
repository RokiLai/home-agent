#include "agent.h"

#include <stdlib.h>
#include <string.h>

typedef struct {
    Agent *agent;
    CURL *curl;
    Buffer line;
    Buffer data;
    char type[128];
    char id[256];
    bool streamed;
} Stream;

static bool take_line(Stream *stream)
{
    char *line = stream->line.data;
    if (stream->line.length && line[stream->line.length - 1] == '\r')
        line[--stream->line.length] = 0;
    if (!stream->line.length) {
        if (*stream->type && handle_event(stream->agent, stream->type, stream->id,
                                          stream->data.data ? stream->data.data : "") != 0)
            return false;
        stream->type[0] = stream->id[0] = 0;
        free(stream->data.data);
        stream->data = (Buffer){0};
    } else {
        char *value = strchr(line, ':');
        if (value && *line != ':') {
            *value++ = 0;
            if (*value == ' ')
                value++;
            if (!strcmp(line, "event")) {
                if (strlen(value) >= sizeof(stream->type))
                    return false;
                strcpy(stream->type, value);
            } else if (!strcmp(line, "id")) {
                if (strlen(value) >= sizeof(stream->id) || strpbrk(value, "\r\n"))
                    return false;
                strcpy(stream->id, value);
            } else if (!strcmp(line, "data")) {
                if ((stream->data.length && !append(&stream->data, "\n", 1)) ||
                    !append(&stream->data, value, strlen(value)))
                    return false;
            }
        }
    }
    stream->line.length = 0;
    if (line)
        line[0] = 0;
    return true;
}

static size_t consume(char *data, size_t size, size_t count, void *context)
{
    Stream *stream = context;
    long status = 0;
    char *content_type = NULL;
    curl_easy_getinfo(stream->curl, CURLINFO_RESPONSE_CODE, &status);
    curl_easy_getinfo(stream->curl, CURLINFO_CONTENT_TYPE, &content_type);
    size_t length = size * count;
    if (status != 200 || !content_type || strncmp(content_type, "text/event-stream", 17) ||
        memchr(data, 0, length))
        return 0;
    stream->streamed = true;
    char *current = data, *end = data + length;
    while (current < end && !stream->agent->restart && !stopping) {
        char *newline = memchr(current, '\n', (size_t)(end - current));
        const char *last = newline ? newline : end;
        if (!append(&stream->line, current, (size_t)(last - current)))
            return 0;
        if (!newline)
            break;
        if (!take_line(stream))
            return 0;
        current = newline + 1;
    }
    return stream->agent->restart || stopping ? 0 : length;
}

static int progress(void *context, curl_off_t total, curl_off_t downloaded,
                    curl_off_t outgoing, curl_off_t uploaded)
{
    (void)total;
    (void)downloaded;
    (void)outgoing;
    (void)uploaded;
    Agent *agent = context;
    if (stopping || agent->restart)
        return 1;
    if (time(NULL) >= agent->next_report)
        report(agent);
    return 0;
}

int stream_events(Agent *agent)
{
    char path[HA_PATH], url[HA_PATH], cursor_path[HA_PATH];
    if (endpoint(agent, "events", path) != 0 ||
        snprintf(url, sizeof(url), "%s%s", agent->server, path) >= (int)sizeof(url) ||
        event_cursor_path(agent, cursor_path) != 0 || retry_ack(agent) != 0 || agent->restart)
        return -1;
    CURL *curl = request(url, 0);
    if (!curl)
        return -1;
    struct curl_slist *headers = curl_slist_append(NULL, "Accept: text/event-stream");
    Buffer cursor = {0};
    if (headers && read_file(cursor_path, &cursor) == 0 && cursor.length &&
        cursor.length < 256 && strlen(cursor.data) == cursor.length && !strpbrk(cursor.data, "\r\n")) {
        char header[280];
        snprintf(header, sizeof(header), "Last-Event-ID: %s", cursor.data);
        struct curl_slist *extended = curl_slist_append(headers, header);
        if (extended)
            headers = extended;
    }
    free(cursor.data);
    Stream stream = {.agent = agent, .curl = curl};
    if (headers) {
        curl_easy_setopt(curl, CURLOPT_HTTPHEADER, headers);
        curl_easy_setopt(curl, CURLOPT_HTTPAUTH, (long)CURLAUTH_BEARER);
        curl_easy_setopt(curl, CURLOPT_XOAUTH2_BEARER, agent->token);
        curl_easy_setopt(curl, CURLOPT_WRITEFUNCTION, consume);
        curl_easy_setopt(curl, CURLOPT_WRITEDATA, &stream);
        curl_easy_setopt(curl, CURLOPT_NOPROGRESS, 0L);
        curl_easy_setopt(curl, CURLOPT_XFERINFOFUNCTION, progress);
        curl_easy_setopt(curl, CURLOPT_XFERINFODATA, agent);
        curl_easy_setopt(curl, CURLOPT_LOW_SPEED_LIMIT, 1L);
        curl_easy_setopt(curl, CURLOPT_LOW_SPEED_TIME, 90L);
        curl_easy_perform(curl);
    }
    free(stream.line.data);
    free(stream.data.data);
    curl_slist_free_all(headers);
    curl_easy_cleanup(curl);
    return stream.streamed ? 0 : -1;
}
