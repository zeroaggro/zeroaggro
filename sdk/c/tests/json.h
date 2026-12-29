/* A small JSON reader for the tests: enough to load the fixtures and to look
 * into the bodies the client sends. Like Go's encoding/json, it turns unpaired
 * surrogate escapes into U+FFFD. */
#ifndef ZA_TEST_JSON_H
#define ZA_TEST_JSON_H

#include "zeroaggro_analytics.h"

typedef enum json_type { JSON_NULL, JSON_BOOL, JSON_NUMBER, JSON_STRING, JSON_ARRAY, JSON_OBJECT } json_type;

typedef struct json {
    json_type type;
    char *key;    /* in an object, else NULL */
    char *text;   /* the decoded string, or a number as written */
    double number;
    bool boolean;
    struct json *child; /* first entry of an array or object */
    struct json *next;  /* next sibling */
} json;

/* Parses exactly one value; NULL if text is not JSON. Free with json_free(). */
json *json_parse(const char *text);
void json_free(json *value);

/* The first entry with this key, or NULL. Accepts NULL. */
const json *json_get(const json *object, const char *key);
size_t json_count(const json *array);

/* A batch built from JSON. */
typedef struct json_batch {
    za_batch batch;
    za_event events[64];
    za_prop props[64][32];
} json_batch;

/* Fills *out, which points into body. False if body breaks the structure that
 * the C types already guarantee (types, unknown, repeated or missing fields,
 * integers that do not fit), so it cannot be passed to za_encode_batch(). An
 * unknown os_family becomes an invalid enum value. */
bool json_to_batch(const json *body, json_batch *out);

/* Reads a whole file into a NUL-terminated string; NULL on failure. */
char *read_fixture(const char *name, size_t *len);

#endif
