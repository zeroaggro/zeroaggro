#include "za_wire.h"

#include "za_number.h"

#include <string.h>

#if defined(__APPLE__)
#include <TargetConditionals.h>
#endif

/* ------------------------------------------------------------- validation */

static bool is_lower_hex(char c)
{
    return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f');
}

static bool is_ident_start(char c)
{
    return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9');
}

/* strlen, but never reads more than max + 1 bytes. */
static size_t bounded_len(const char *s, size_t max)
{
    size_t n = 0;
    while (n <= max && s[n] != '\0') {
        n++;
    }
    return n;
}

/* ^[a-z0-9][a-z0-9._-]{0,max-1}$, shared by event names and prop keys. */
static za_error validate_ident(const char *s, size_t max)
{
    if (s == NULL) {
        return ZA_ERR_INVALID_ARG;
    }
    if (bounded_len(s, max) > max) {
        return ZA_ERR_TOO_LONG;
    }
    if (!is_ident_start(s[0])) {
        return ZA_ERR_INVALID_FORMAT;
    }
    for (size_t i = 1; s[i] != '\0'; i++) {
        if (!is_ident_start(s[i]) && s[i] != '.' && s[i] != '_' && s[i] != '-') {
            return ZA_ERR_INVALID_FORMAT;
        }
    }
    return ZA_OK;
}

za_error za_validate_public_key(const char *public_key)
{
    static const char prefix[] = "za_pub_";
    const size_t prefix_len = sizeof prefix - 1;
    if (public_key == NULL) {
        return ZA_ERR_INVALID_ARG;
    }
    if (strncmp(public_key, prefix, prefix_len) != 0) {
        return ZA_ERR_INVALID_FORMAT;
    }
    for (size_t i = 0; i < 32; i++) {
        if (!is_lower_hex(public_key[prefix_len + i])) { /* stops at the NUL */
            return ZA_ERR_INVALID_FORMAT;
        }
    }
    return public_key[prefix_len + 32] == '\0' ? ZA_OK : ZA_ERR_TOO_LONG;
}

za_error za_validate_event_name(const char *event_name)
{
    return validate_ident(event_name, ZA_MAX_EVENT_NAME_LEN);
}

za_error za_validate_prop_key(const char *key)
{
    return validate_ident(key, ZA_MAX_PROP_KEY_LEN);
}

za_error za_validate_game_version(const char *game_version)
{
    if (game_version == NULL) {
        return ZA_ERR_INVALID_ARG;
    }
    size_t len = bounded_len(game_version, ZA_MAX_GAME_VERSION_LEN);
    if (len > ZA_MAX_GAME_VERSION_LEN) {
        return ZA_ERR_TOO_LONG;
    }
    for (size_t i = 0; i < len; i++) {
        if (game_version[i] < 0x20 || game_version[i] > 0x7e) {
            return ZA_ERR_INVALID_FORMAT;
        }
    }
    if (len > 0 && (game_version[0] == ' ' || game_version[len - 1] == ' ')) {
        return ZA_ERR_INVALID_FORMAT;
    }
    return ZA_OK;
}

/* Decodes one code point at s and returns its length in bytes, or 0 for
 * anything but well-formed UTF-8 (overlong forms, surrogates, values above
 * U+10FFFF, stray or missing continuation bytes). A NUL ends the string and is
 * never a continuation byte, so this does not read past it. */
static size_t decode_utf8(const unsigned char *s, uint32_t *code_point)
{
    size_t len;
    uint32_t cp, min;
    if (s[0] < 0x80) {
        *code_point = s[0];
        return 1;
    } else if ((s[0] & 0xe0) == 0xc0) {
        len = 2;
        cp = s[0] & 0x1fu;
        min = 0x80;
    } else if ((s[0] & 0xf0) == 0xe0) {
        len = 3;
        cp = s[0] & 0x0fu;
        min = 0x800;
    } else if ((s[0] & 0xf8) == 0xf0) {
        len = 4;
        cp = s[0] & 0x07u;
        min = 0x10000;
    } else {
        return 0;
    }
    for (size_t i = 1; i < len; i++) {
        if ((s[i] & 0xc0) != 0x80) {
            return 0;
        }
        cp = (cp << 6) | (s[i] & 0x3fu);
    }
    if (cp < min || cp > 0x10ffff || (cp >= 0xd800 && cp <= 0xdfff)) {
        return 0;
    }
    *code_point = cp;
    return len;
}

za_error za_validate_prop_string(const char *value)
{
    if (value == NULL) {
        return ZA_ERR_INVALID_ARG;
    }
    if (bounded_len(value, ZA_MAX_PROP_STRING_LEN) > ZA_MAX_PROP_STRING_LEN) {
        return ZA_ERR_TOO_LONG;
    }
    const unsigned char *s = (const unsigned char *)value;
    while (*s != '\0') {
        uint32_t cp;
        size_t n = decode_utf8(s, &cp);
        if (n == 0 || cp < 0x20 || (cp >= 0x7f && cp <= 0x9f) || cp == 0xfffd) {
            return ZA_ERR_INVALID_FORMAT;
        }
        s += n;
    }
    return ZA_OK;
}

/* ^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$ */
static za_error validate_session_id(const char *s)
{
    if (s == NULL) {
        return ZA_ERR_INVALID_ARG;
    }
    for (int i = 0; i < ZA_SESSION_ID_LEN; i++) {
        char c = s[i];
        bool ok;
        switch (i) {
        case 8:
        case 13:
        case 18:
        case 23:
            ok = c == '-';
            break;
        case 14: /* version */
            ok = c == '4';
            break;
        case 19: /* RFC 4122 variant */
            ok = c == '8' || c == '9' || c == 'a' || c == 'b';
            break;
        default:
            ok = is_lower_hex(c);
        }
        if (!ok) { /* stops at the NUL */
            return ZA_ERR_INVALID_FORMAT;
        }
    }
    return s[ZA_SESSION_ID_LEN] == '\0' ? ZA_OK : ZA_ERR_INVALID_FORMAT;
}

static int compare_keys(const char *a, const char *b)
{
    return strcmp(a, b); /* compares as unsigned char: byte order */
}

/* Fills order[] with the prop indexes sorted by key. No key may be NULL. */
static void sort_props(const za_prop *props, size_t count, size_t order[ZA_MAX_PROPS_PER_EVENT])
{
    for (size_t i = 0; i < count; i++) {
        size_t j = i;
        for (; j > 0 && compare_keys(props[order[j - 1]].key, props[i].key) > 0; j--) {
            order[j] = order[j - 1];
        }
        order[j] = i;
    }
}

static za_error validate_prop_value(const za_prop *prop)
{
    switch (prop->kind) {
    case ZA_PROP_STRING:
        return za_validate_prop_string(prop->str_val);
    case ZA_PROP_NUMBER:
        return za_is_finite(prop->num_val) ? ZA_OK : ZA_ERR_NOT_FINITE;
    case ZA_PROP_BOOL:
        return ZA_OK;
    }
    return ZA_ERR_INVALID_ARG;
}

static za_error validate_props(const za_prop *props, size_t count)
{
    if (count > ZA_MAX_PROPS_PER_EVENT) {
        return ZA_ERR_TOO_MANY_PROPS;
    }
    if (count > 0 && props == NULL) {
        return ZA_ERR_INVALID_ARG;
    }
    for (size_t i = 0; i < count; i++) {
        if (props[i].key == NULL) {
            return ZA_ERR_INVALID_ARG;
        }
    }
    /* In key order, so the error does not depend on the caller's order. */
    size_t order[ZA_MAX_PROPS_PER_EVENT];
    sort_props(props, count, order);
    for (size_t i = 0; i < count; i++) {
        const za_prop *prop = &props[order[i]];
        za_error err = za_validate_prop_key(prop->key);
        if (err == ZA_OK && i > 0 && compare_keys(props[order[i - 1]].key, prop->key) == 0) {
            err = ZA_ERR_INVALID_FORMAT;
        }
        if (err == ZA_OK) {
            err = validate_prop_value(prop);
        }
        if (err != ZA_OK) {
            return err;
        }
    }
    return ZA_OK;
}

za_error za_validate_event(const za_event *event)
{
    za_error err = za_validate_event_name(event->name);
    if (err != ZA_OK) {
        return err;
    }
    if (event->elapsed_ms < 0 || event->elapsed_ms > ZA_MAX_ELAPSED_MS) {
        return ZA_ERR_OUT_OF_RANGE;
    }
    return validate_props(event->props, event->prop_count);
}

/* Same order of checks as Batch.Validate in public/pkg/analytics. */
static za_error validate_batch(const za_batch *batch)
{
    za_error err = validate_session_id(batch->session_id);
    if (err == ZA_OK && batch->game_version != NULL) {
        err = za_validate_game_version(batch->game_version);
    }
    if (err != ZA_OK) {
        return err;
    }
    if (za_os_name(za_resolve_os(batch->os_family)) == NULL) {
        return ZA_ERR_INVALID_ARG;
    }
    if (batch->event_count < 1 || batch->event_count > ZA_MAX_EVENTS_PER_BATCH) {
        return ZA_ERR_OUT_OF_RANGE;
    }
    if (batch->events == NULL) {
        return ZA_ERR_INVALID_ARG;
    }
    for (size_t i = 0; i < batch->event_count; i++) {
        const za_event *event = &batch->events[i];
        if (event->seq < 1) {
            return ZA_ERR_OUT_OF_RANGE;
        }
        err = za_validate_event(event);
        if (err != ZA_OK) {
            return err;
        }
        if (i > 0 && event->seq <= batch->events[i - 1].seq) {
            return ZA_ERR_OUT_OF_RANGE;
        }
    }
    return ZA_OK;
}

/* -------------------------------------------------------------- OS family */

za_os_family za_resolve_os(za_os_family family)
{
    if (family != ZA_OS_AUTO) {
        return family;
    }
#if defined(_WIN32)
    return ZA_OS_WINDOWS;
#elif defined(__EMSCRIPTEN__)
    return ZA_OS_WEB;
#elif defined(__ANDROID__)
    return ZA_OS_ANDROID;
#elif defined(__APPLE__) && TARGET_OS_IOS
    return ZA_OS_IOS;
#elif defined(__APPLE__) && TARGET_OS_OSX
    return ZA_OS_MACOS;
#elif defined(__linux__)
    return ZA_OS_LINUX;
#else
    return ZA_OS_OTHER;
#endif
}

const char *za_os_name(za_os_family family)
{
    switch (family) {
    case ZA_OS_WINDOWS:
        return "windows";
    case ZA_OS_LINUX:
        return "linux";
    case ZA_OS_MACOS:
        return "macos";
    case ZA_OS_ANDROID:
        return "android";
    case ZA_OS_IOS:
        return "ios";
    case ZA_OS_WEB:
        return "web";
    case ZA_OS_OTHER:
        return "other";
    case ZA_OS_AUTO:
        break;
    }
    return NULL;
}

/* --------------------------------------------------------------- encoding */

static void write_bytes(za_writer *w, const char *s, size_t n)
{
    if (w->len < w->cap) {
        size_t room = w->cap - w->len;
        memcpy(w->buf + w->len, s, n < room ? n : room);
    }
    w->len += n;
}

static void write_text(za_writer *w, const char *s)
{
    write_bytes(w, s, strlen(s));
}

static void write_string(za_writer *w, const char *s)
{
    write_bytes(w, "\"", 1);
    for (; *s != '\0'; s++) {
        if (*s == '"' || *s == '\\') {
            write_bytes(w, "\\", 1);
        }
        write_bytes(w, s, 1);
    }
    write_bytes(w, "\"", 1);
}

static void write_integer(za_writer *w, int64_t v) /* v >= 0 */
{
    char digits[20];
    size_t at = sizeof digits;
    do {
        digits[--at] = (char)('0' + v % 10);
        v /= 10;
    } while (v != 0);
    write_bytes(w, digits + at, sizeof digits - at);
}

static void write_prop_value(za_writer *w, const za_prop *prop)
{
    char number[ZA_NUMBER_BUF];
    switch (prop->kind) {
    case ZA_PROP_STRING:
        write_string(w, prop->str_val);
        break;
    case ZA_PROP_NUMBER:
        write_bytes(w, number, za_format_number(prop->num_val, number));
        break;
    case ZA_PROP_BOOL:
        write_text(w, prop->bool_val ? "true" : "false");
        break;
    }
}

void za_write_batch_head(za_writer *w, const char *session_id, const char *game_version,
                         za_os_family family)
{
    write_text(w, "{\"v\":1,\"session_id\":");
    write_string(w, session_id);
    write_text(w, ",\"game_version\":");
    write_string(w, game_version);
    write_text(w, ",\"os_family\":");
    write_string(w, za_os_name(family));
    write_text(w, ",\"events\":[");
}

void za_write_event(za_writer *w, const za_event *event)
{
    write_text(w, "{\"seq\":");
    write_integer(w, event->seq);
    write_text(w, ",\"name\":");
    write_string(w, event->name);
    write_text(w, ",\"elapsed_ms\":");
    write_integer(w, event->elapsed_ms);
    if (event->prop_count > 0) {
        size_t order[ZA_MAX_PROPS_PER_EVENT];
        sort_props(event->props, event->prop_count, order);
        write_text(w, ",\"props\":{");
        for (size_t i = 0; i < event->prop_count; i++) {
            const za_prop *prop = &event->props[order[i]];
            if (i > 0) {
                write_text(w, ",");
            }
            write_string(w, prop->key);
            write_text(w, ":");
            write_prop_value(w, prop);
        }
        write_text(w, "}");
    }
    write_text(w, "}");
}

void za_write_batch_separator(za_writer *w)
{
    write_text(w, ",");
}

void za_write_batch_tail(za_writer *w)
{
    write_text(w, "]}");
}

za_error za_encode_batch(const za_batch *batch, char *buf, size_t buf_size, size_t *out_len)
{
    if (out_len != NULL) {
        *out_len = 0;
    }
    if (batch == NULL || (buf == NULL && buf_size != 0)) {
        return ZA_ERR_INVALID_ARG;
    }
    za_error err = validate_batch(batch);
    if (err != ZA_OK) {
        return err;
    }
    za_writer w = {buf, buf_size, 0};
    za_write_batch_head(&w, batch->session_id,
                        batch->game_version != NULL ? batch->game_version : "",
                        za_resolve_os(batch->os_family));
    for (size_t i = 0; i < batch->event_count; i++) {
        if (i > 0) {
            za_write_batch_separator(&w);
        }
        za_write_event(&w, &batch->events[i]);
    }
    za_write_batch_tail(&w);
    if (out_len != NULL) {
        *out_len = w.len;
    }
    if (w.len > ZA_MAX_BATCH_BYTES) {
        return ZA_ERR_TOO_LARGE;
    }
    if (buf != NULL) {
        if (w.len >= buf_size) {
            return ZA_ERR_TOO_LARGE;
        }
        buf[w.len] = '\0';
    }
    return ZA_OK;
}
