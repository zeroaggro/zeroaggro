#include "json.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct parser {
    const char *at;
    bool failed;
} parser;

static json *parse_value(parser *p);

static void skip_space(parser *p)
{
    while (*p->at == ' ' || *p->at == '\t' || *p->at == '\n' || *p->at == '\r') {
        p->at++;
    }
}

static bool accept(parser *p, char c)
{
    skip_space(p);
    if (*p->at != c) {
        return false;
    }
    p->at++;
    return true;
}

static uint32_t parse_hex4(parser *p)
{
    uint32_t v = 0;
    for (int i = 0; i < 4; i++) {
        char c = *p->at;
        uint32_t digit;
        if (c >= '0' && c <= '9') {
            digit = (uint32_t)(c - '0');
        } else if (c >= 'a' && c <= 'f') {
            digit = (uint32_t)(c - 'a') + 10;
        } else if (c >= 'A' && c <= 'F') {
            digit = (uint32_t)(c - 'A') + 10;
        } else {
            p->failed = true;
            return 0;
        }
        v = v * 16 + digit;
        p->at++;
    }
    return v;
}

static char *put_utf8(char *out, uint32_t cp)
{
    if (cp < 0x80) {
        *out++ = (char)cp;
    } else if (cp < 0x800) {
        *out++ = (char)(0xc0 | (cp >> 6));
        *out++ = (char)(0x80 | (cp & 0x3f));
    } else if (cp < 0x10000) {
        *out++ = (char)(0xe0 | (cp >> 12));
        *out++ = (char)(0x80 | ((cp >> 6) & 0x3f));
        *out++ = (char)(0x80 | (cp & 0x3f));
    } else {
        *out++ = (char)(0xf0 | (cp >> 18));
        *out++ = (char)(0x80 | ((cp >> 12) & 0x3f));
        *out++ = (char)(0x80 | ((cp >> 6) & 0x3f));
        *out++ = (char)(0x80 | (cp & 0x3f));
    }
    return out;
}

static char *parse_string(parser *p)
{
    if (!accept(p, '"')) {
        p->failed = true;
        return NULL;
    }
    const char *end = p->at;
    while (*end != '\0' && *end != '"') {
        end += *end == '\\' && end[1] != '\0' ? 2 : 1;
    }
    /* Decoding never makes a string longer. */
    char *text = malloc((size_t)(end - p->at) + 1);
    if (text == NULL) {
        abort();
    }
    char *out = text;
    while (*p->at != '"' && !p->failed) {
        unsigned char c = (unsigned char)*p->at;
        if (c < 0x20) { /* also the end of the input */
            p->failed = true;
            break;
        }
        p->at++;
        if (c != '\\') {
            *out++ = (char)c;
            continue;
        }
        static const char escapes[] = "\"\\/bfnrt";
        static const char values[] = "\"\\/\b\f\n\r\t";
        char e = *p->at;
        const char *known = e != '\0' ? strchr(escapes, e) : NULL;
        if (known != NULL) {
            p->at++;
            *out++ = values[known - escapes];
        } else if (e == 'u') {
            p->at++;
            uint32_t cp = parse_hex4(p);
            if (cp >= 0xd800 && cp < 0xdc00 && p->at[0] == '\\' && p->at[1] == 'u') {
                parser low = {p->at + 2, false};
                uint32_t second = parse_hex4(&low);
                if (!low.failed && second >= 0xdc00 && second < 0xe000) {
                    cp = 0x10000 + ((cp - 0xd800) << 10) + (second - 0xdc00);
                    p->at = low.at;
                }
            }
            if (cp == 0) {
                p->failed = true; /* C strings cannot hold it; no fixture does */
            }
            out = put_utf8(out, cp >= 0xd800 && cp < 0xe000 ? 0xfffd : cp);
        } else {
            p->failed = true;
        }
    }
    *out = '\0';
    if (!p->failed) {
        p->at++;
    }
    return text;
}

static void parse_entries(parser *p, json *parent, char close)
{
    json **link = &parent->child;
    p->at++;
    if (accept(p, close)) {
        return;
    }
    do {
        char *key = NULL;
        if (close == '}') {
            key = parse_string(p);
            if (!accept(p, ':')) {
                p->failed = true;
            }
        }
        json *entry = p->failed ? NULL : parse_value(p);
        if (entry == NULL) {
            free(key);
            return;
        }
        entry->key = key;
        *link = entry;
        link = &entry->next;
    } while (!p->failed && accept(p, ','));
    if (!accept(p, close)) {
        p->failed = true;
    }
}

static bool parse_word(parser *p, const char *word)
{
    size_t n = strlen(word);
    if (strncmp(p->at, word, n) != 0) {
        p->failed = true;
        return false;
    }
    p->at += n;
    return true;
}

static json *parse_value(parser *p)
{
    json *v = calloc(1, sizeof *v);
    if (v == NULL) {
        abort();
    }
    skip_space(p);
    char c = *p->at;
    if (c == '{') {
        v->type = JSON_OBJECT;
        parse_entries(p, v, '}');
    } else if (c == '[') {
        v->type = JSON_ARRAY;
        parse_entries(p, v, ']');
    } else if (c == '"') {
        v->type = JSON_STRING;
        v->text = parse_string(p);
    } else if (c == 't') {
        v->type = JSON_BOOL;
        v->boolean = parse_word(p, "true");
    } else if (c == 'f') {
        v->type = JSON_BOOL;
        parse_word(p, "false");
    } else if (c == 'n') {
        v->type = JSON_NULL;
        parse_word(p, "null");
    } else if (c == '-' || (c >= '0' && c <= '9')) {
        v->type = JSON_NUMBER;
        size_t n = strspn(p->at, "+-.0123456789eE");
        v->text = calloc(1, n + 1);
        if (v->text == NULL) {
            abort();
        }
        memcpy(v->text, p->at, n);
        v->number = strtod(v->text, NULL);
        p->at += n;
    } else {
        p->failed = true;
    }
    return v;
}

json *json_parse(const char *text)
{
    parser p = {text, false};
    json *v = parse_value(&p);
    skip_space(&p);
    if (p.failed || *p.at != '\0') {
        json_free(v);
        return NULL;
    }
    return v;
}

void json_free(json *value)
{
    while (value != NULL) {
        json *next = value->next;
        json_free(value->child);
        free(value->key);
        free(value->text);
        free(value);
        value = next;
    }
}

const json *json_get(const json *object, const char *key)
{
    const json *v = object != NULL ? object->child : NULL;
    while (v != NULL && (v->key == NULL || strcmp(v->key, key) != 0)) {
        v = v->next;
    }
    return v;
}

size_t json_count(const json *array)
{
    size_t n = 0;
    for (const json *v = array != NULL ? array->child : NULL; v != NULL; v = v->next) {
        n++;
    }
    return n;
}

/* Reads a plain JSON integer in [min, max]. */
static bool to_integer(const json *v, int64_t min, int64_t max, int64_t *out)
{
    if (v == NULL || v->type != JSON_NUMBER || strpbrk(v->text, ".eE") != NULL ||
        strlen(v->text) > 18) {
        return false;
    }
    *out = strtoll(v->text, NULL, 10);
    return *out >= min && *out <= max;
}

/* Whether an object has only these fields, each at most once. */
static bool only_fields(const json *object, const char *const *fields)
{
    for (const json *v = object->child; v != NULL; v = v->next) {
        const char *const *f = fields;
        while (*f != NULL && strcmp(*f, v->key) != 0) {
            f++;
        }
        if (*f == NULL || json_get(object, v->key) != v) {
            return false;
        }
    }
    return true;
}

static bool to_props(const json *props, za_prop *out, size_t *count)
{
    *count = 0;
    for (const json *v = props->child; v != NULL; v = v->next) {
        if (*count == 32) {
            return false;
        }
        za_prop *p = &out[(*count)++];
        if (v->type == JSON_STRING) {
            *p = za_prop_str(v->key, v->text);
        } else if (v->type == JSON_NUMBER) {
            *p = za_prop_num(v->key, v->number);
        } else if (v->type == JSON_BOOL) {
            *p = za_prop_bool(v->key, v->boolean);
        } else {
            return false;
        }
    }
    return true;
}

static za_os_family to_os(const char *name)
{
    static const char *const names[] = {"windows", "linux", "macos", "android",
                                        "ios",     "web",   "other"};
    for (int i = 0; i < 7; i++) {
        if (strcmp(names[i], name) == 0) {
            return (za_os_family)(ZA_OS_WINDOWS + i);
        }
    }
    return (za_os_family)99;
}

bool json_to_batch(const json *body, json_batch *out)
{
    static const char *const batch_fields[] = {"v",      "session_id", "game_version", "os_family",
                                               "events", NULL};
    static const char *const event_fields[] = {"seq", "name", "elapsed_ms", "props", NULL};
    memset(out, 0, sizeof *out);
    if (body == NULL || body->type != JSON_OBJECT || !only_fields(body, batch_fields)) {
        return false;
    }
    const json *session = json_get(body, "session_id");
    const json *version = json_get(body, "game_version");
    const json *os = json_get(body, "os_family");
    const json *events = json_get(body, "events");
    int64_t v;
    if (!to_integer(json_get(body, "v"), 1, 1, &v) || session == NULL ||
        session->type != JSON_STRING || (version != NULL && version->type != JSON_STRING) ||
        os == NULL || os->type != JSON_STRING || events == NULL || events->type != JSON_ARRAY ||
        json_count(events) > 64) {
        return false;
    }
    out->batch.session_id = session->text;
    out->batch.game_version = version != NULL ? version->text : NULL;
    out->batch.os_family = to_os(os->text);
    out->batch.events = out->events;
    for (const json *e = events->child; e != NULL; e = e->next) {
        za_event *event = &out->events[out->batch.event_count];
        int64_t seq;
        const json *name = json_get(e, "name");
        const json *props = json_get(e, "props");
        if (e->type != JSON_OBJECT || !only_fields(e, event_fields) ||
            !to_integer(json_get(e, "seq"), INT32_MIN, INT32_MAX, &seq) || name == NULL ||
            name->type != JSON_STRING ||
            !to_integer(json_get(e, "elapsed_ms"), INT64_MIN, INT64_MAX, &event->elapsed_ms)) {
            return false;
        }
        if (props != NULL) {
            if (props->type != JSON_OBJECT ||
                !to_props(props, out->props[out->batch.event_count], &event->prop_count)) {
                return false;
            }
            event->props = out->props[out->batch.event_count];
        }
        event->seq = (int32_t)seq;
        event->name = name->text;
        out->batch.event_count++;
    }
    return true;
}

char *read_fixture(const char *name, size_t *len)
{
    const char *dir = getenv("ZA_TESTDATA_DIR");
    char path[1024];
    snprintf(path, sizeof path, "%s/%s", dir != NULL ? dir : ZA_TESTDATA_DIR, name);
    FILE *f = fopen(path, "rb");
    if (f == NULL) {
        fprintf(stderr, "cannot open %s\n", path);
        return NULL;
    }
    size_t cap = 256 * 1024; /* the largest fixture has 64 KiB */
    char *data = malloc(cap + 1);
    if (data == NULL) {
        abort();
    }
    *len = fread(data, 1, cap, f);
    data[*len] = '\0';
    fclose(f);
    return data;
}
