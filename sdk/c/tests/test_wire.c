/* Validation and canonical encoding, pinned by the golden fixtures of the wire
 * contract in public/pkg/analytics/testdata/. */
#include "json.h"
#include "test.h"

#include <float.h>
#include <locale.h>
#include <math.h>
#include <stdlib.h>
#include <string.h>

static const char SESSION[] = "550e8400-e29b-41d4-a716-446655440000";

static char output[ZA_MAX_BATCH_BYTES + 1];
static json_batch decoded; /* too large for the stack on some platforms */

/* Encodes one event with these props. */
static za_error encode_props(const za_prop *props, size_t count, size_t *len)
{
    za_event event = {1, "e", 0, props, count};
    za_batch batch = {SESSION, "", ZA_OS_WEB, &event, 1};
    return za_encode_batch(&batch, output, sizeof output, len);
}

static za_error encode_string(const char *s)
{
    za_prop prop = za_prop_str("s", s);
    return encode_props(&prop, 1, NULL);
}

/* ---------------------------------------------------------------- fixtures */

static void test_valid_fixtures_encode_byte_for_byte(void)
{
    static const char *const names[] = {"valid_minimal.json", "valid_session_and_levels.json",
                                        "valid_boundaries.json", "valid_max_size.json"};
    for (size_t i = 0; i < 4; i++) {
        size_t want_len = 0, len = 0, measured = 0;
        char *want = read_fixture(names[i], &want_len);
        CHECKF(want != NULL, "%s", names[i]);
        if (want == NULL) {
            continue;
        }
        json *body = json_parse(want);
        CHECKF(json_to_batch(body, &decoded), "%s", names[i]);
        CHECK(za_encode_batch(&decoded.batch, NULL, 0, &measured) == ZA_OK);
        CHECK(za_encode_batch(&decoded.batch, output, sizeof output, &len) == ZA_OK);
        CHECKF(len == want_len && memcmp(output, want, len) == 0, "%s: %u bytes, want %u", names[i],
               (unsigned)len, (unsigned)want_len);
        CHECK(measured == len && output[len] == '\0');
        json_free(body);
        free(want);
    }
}

/* The first events of valid_session_and_levels.json, written by hand as a
 * library user would, with the props out of order. */
static void test_hand_written_batch(void)
{
    za_prop start[] = {za_prop_str("level", "1-1"), za_prop_num("attempt", 1)};
    za_prop end[] = {za_prop_str("outcome", "pass"), za_prop_str("level", "1-1"),
                     za_prop_num("duration_ms", 64200), za_prop_num("attempt", 1)};
    za_prop buy[] = {za_prop_str("skin", "D\xc3\xa4mmerung"), za_prop_bool("first", true),
                     za_prop_num("discount", 0.25)};
    za_event events[] = {{1, "session.start", 0, NULL, 0},
                         {2, "level.start", 4200, start, 2},
                         {3, "level.end", 68400, end, 4},
                         {8, "shop.purchase", 150250, buy, 3}};
    za_batch batch = {SESSION, "0.4.2", ZA_OS_WINDOWS, events, 4};
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_OK);
    CHECK(strcmp(output,
                 "{\"v\":1,\"session_id\":\"550e8400-e29b-41d4-a716-446655440000\","
                 "\"game_version\":\"0.4.2\",\"os_family\":\"windows\",\"events\":["
                 "{\"seq\":1,\"name\":\"session.start\",\"elapsed_ms\":0},"
                 "{\"seq\":2,\"name\":\"level.start\",\"elapsed_ms\":4200,\"props\":"
                 "{\"attempt\":1,\"level\":\"1-1\"}},"
                 "{\"seq\":3,\"name\":\"level.end\",\"elapsed_ms\":68400,\"props\":"
                 "{\"attempt\":1,\"duration_ms\":64200,\"level\":\"1-1\",\"outcome\":\"pass\"}},"
                 "{\"seq\":8,\"name\":\"shop.purchase\",\"elapsed_ms\":150250,\"props\":"
                 "{\"discount\":0.25,\"first\":true,\"skin\":\"D\xc3\xa4mmerung\"}}]}") == 0);
}

static void test_accept_cases_encode_canonically(void)
{
    size_t file_len = 0;
    char *text = read_fixture("accept_cases.json", &file_len);
    json *file = text != NULL ? json_parse(text) : NULL;
    int count = 0;
    const json *cases = json_get(file, "cases");
    for (const json *c = cases != NULL ? cases->child : NULL; c != NULL; c = c->next, count++) {
        const char *name = json_get(c, "name")->text;
        json *body = json_parse(json_get(c, "body")->text);
        CHECKF(json_to_batch(body, &decoded), "%s", name);
        CHECKF(za_encode_batch(&decoded.batch, output, sizeof output, NULL) == ZA_OK, "%s", name);
        CHECKF(strcmp(output, json_get(c, "canonical")->text) == 0, "%s: %s", name, output);
        json_free(body);
    }
    CHECKF(count >= 11, "only %d cases", count);
    json_free(file);
    free(text);
}

/* The za_error for a (field, code) pair of invalid_cases.json. */
static za_error expected_error(const char *field, const char *code)
{
    if (strcmp(field, "os_family") == 0) {
        return ZA_ERR_INVALID_ARG; /* an enum in C */
    } else if (strcmp(code, "bad_format") == 0 || strcmp(code, "duplicate_key") == 0) {
        return ZA_ERR_INVALID_FORMAT;
    } else if (strcmp(code, "too_long") == 0) {
        return ZA_ERR_TOO_LONG;
    } else if (strcmp(code, "not_finite") == 0) {
        return ZA_ERR_NOT_FINITE;
    } else if (strcmp(code, "bad_count") == 0 && strcmp(field, "events") != 0) {
        return ZA_ERR_TOO_MANY_PROPS;
    } else if (strcmp(code, "bad_count") == 0 || strcmp(code, "out_of_range") == 0 ||
               strcmp(code, "not_increasing") == 0) {
        return ZA_ERR_OUT_OF_RANGE;
    }
    return ZA_OK; /* no value rule: must not get here */
}

/* Cases that are about JSON itself cannot be expressed with za_batch. All
 * others must be refused for the matching reason. */
static void test_invalid_cases_are_refused(void)
{
    size_t file_len = 0;
    char *text = read_fixture("invalid_cases.json", &file_len);
    json *file = text != NULL ? json_parse(text) : NULL;
    int checked = 0, structural = 0;
    const json *cases = json_get(file, "cases");
    for (const json *c = cases != NULL ? cases->child : NULL; c != NULL; c = c->next) {
        const char *name = json_get(c, "name")->text;
        const char *field = json_get(c, "field")->text;
        const char *code = json_get(c, "code")->text;
        const json *body_text = json_get(c, "body");
        json *body = body_text != NULL ? json_parse(body_text->text) : NULL;
        if (strcmp(code, "too_large") == 0 || !json_to_batch(body, &decoded)) {
            static const char *const json_codes[] = {
                "too_large",     "malformed_json", "wrong_type",          "unknown_field",
                "duplicate_key", "missing",        "unsupported_version", "out_of_range"};
            bool is_json_code = false;
            for (size_t i = 0; i < 8; i++) {
                is_json_code = is_json_code || strcmp(json_codes[i], code) == 0;
            }
            CHECKF(is_json_code, "%s: value rule %s was not checked", name, code);
            structural++;
        } else {
            size_t len = 1;
            za_error err = za_encode_batch(&decoded.batch, output, sizeof output, &len);
            CHECKF(err != ZA_OK && err == expected_error(field, code), "%s: got %d for %s", name,
                   (int)err, code);
            CHECK(len == 0);
            checked++;
        }
        json_free(body);
    }
    CHECKF(checked >= 50, "only %d value cases (%d structural)", checked, structural);
    printf("     %d value cases refused, %d cases are about JSON structure\n", checked, structural);
    json_free(file);
    free(text);
}

/* -------------------------------------------------------------- validators */

static void test_public_key(void)
{
    CHECK(za_validate_public_key("za_pub_0123456789abcdef0123456789abcdef") == ZA_OK);
    CHECK(za_validate_public_key(NULL) == ZA_ERR_INVALID_ARG);
    static const char *const bad[] = {"",
                                      "za_pub_",
                                      "za_pub_0123456789abcdef0123456789abcde",
                                      "za_pub_0123456789ABCDEF0123456789abcdef",
                                      "za_pub_0123456789abcdef0123456789abcdeg",
                                      "za_prv_0123456789abcdef0123456789abcdef",
                                      " za_pub_0123456789abcdef0123456789abcdef"};
    for (size_t i = 0; i < sizeof bad / sizeof bad[0]; i++) {
        CHECKF(za_validate_public_key(bad[i]) == ZA_ERR_INVALID_FORMAT, "%s", bad[i]);
    }
    CHECK(za_validate_public_key("za_pub_0123456789abcdef0123456789abcdef0") == ZA_ERR_TOO_LONG);
    CHECK(za_validate_public_key("za_pub_0123456789abcdef0123456789abcdef\n") == ZA_ERR_TOO_LONG);
}

static void test_names_and_keys(void)
{
    char longest[66];
    memset(longest, 'a', sizeof longest);

    longest[64] = '\0';
    CHECK(za_validate_event_name(longest) == ZA_OK);
    CHECK(za_validate_prop_string(longest) == ZA_OK);
    CHECK(za_validate_prop_key(longest) == ZA_ERR_TOO_LONG);
    longest[64] = 'a';
    longest[65] = '\0';
    CHECK(za_validate_event_name(longest) == ZA_ERR_TOO_LONG);
    CHECK(za_validate_prop_string(longest) == ZA_ERR_TOO_LONG);
    longest[33] = '\0';
    CHECK(za_validate_prop_key(longest) == ZA_ERR_TOO_LONG);
    CHECK(za_validate_game_version(longest) == ZA_ERR_TOO_LONG);
    longest[32] = '\0';
    CHECK(za_validate_prop_key(longest) == ZA_OK);
    CHECK(za_validate_game_version(longest) == ZA_OK);

    static const char *const good[] = {"a", "0", "a.b_c-d", "9z", "session.start"};
    static const char *const bad[] = {"", ".a", "_a", "-a", "A", "aB", "a b", "a\n", "\xc3\xa4", "a/"};
    for (size_t i = 0; i < sizeof good / sizeof good[0]; i++) {
        CHECKF(za_validate_event_name(good[i]) == ZA_OK, "%s", good[i]);
        CHECKF(za_validate_prop_key(good[i]) == ZA_OK, "%s", good[i]);
    }
    for (size_t i = 0; i < sizeof bad / sizeof bad[0]; i++) {
        CHECKF(za_validate_event_name(bad[i]) == ZA_ERR_INVALID_FORMAT, "%s", bad[i]);
        CHECKF(za_validate_prop_key(bad[i]) == ZA_ERR_INVALID_FORMAT, "%s", bad[i]);
    }
    CHECK(za_validate_event_name(NULL) == ZA_ERR_INVALID_ARG);
    CHECK(za_validate_prop_key(NULL) == ZA_ERR_INVALID_ARG);
}

static void test_game_version(void)
{
    static const char *const good[] = {"", "1.0", "1.0 beta", "~!\"\\"};
    static const char *const bad[] = {" ", " 1", "1 ", "1\t", "1\x7f", "1\n", "\xc3\xa9"};
    for (size_t i = 0; i < sizeof good / sizeof good[0]; i++) {
        CHECKF(za_validate_game_version(good[i]) == ZA_OK, "%s", good[i]);
    }
    for (size_t i = 0; i < sizeof bad / sizeof bad[0]; i++) {
        CHECKF(za_validate_game_version(bad[i]) == ZA_ERR_INVALID_FORMAT, "%s", bad[i]);
    }
    CHECK(za_validate_game_version(NULL) == ZA_ERR_INVALID_ARG);
}

static void test_prop_strings(void)
{
    static const char *const good[] = {
        "",
        " ",
        "~",
        "\xc2\xa0",         /* U+00A0, the first after the C1 controls */
        "\xdf\xbf",         /* U+07FF */
        "\xe0\xa0\x80",     /* U+0800 */
        "\xed\x9f\xbf",     /* U+D7FF, just below the surrogates */
        "\xee\x80\x80",     /* U+E000, just above them */
        "\xef\xbf\xbc",     /* U+FFFC */
        "\xef\xbf\xbe",     /* U+FFFE */
        "\xf0\x90\x80\x80", /* U+10000 */
        "\xf4\x8f\xbf\xbf"  /* U+10FFFF */
    };
    static const char *const bad[] = {
        "\x01", "\x1f", "a\nb", "\x7f",
        "\xc2\x80",         /* U+0080 */
        "\xc2\x9f",         /* U+009F */
        "\xef\xbf\xbd",     /* U+FFFD */
        "\x80",             /* stray continuation byte */
        "\xc3",             /* cut off */
        "\xe2\x82",         /* cut off */
        "\xf0\x9f\x98",     /* cut off */
        "\xc3(",            /* no continuation byte */
        "\xc0\xaf",         /* overlong '/' */
        "\xc1\xbf",         /* overlong */
        "\xe0\x9f\xbf",     /* overlong */
        "\xf0\x8f\xbf\xbf", /* overlong */
        "\xed\xa0\x80",     /* surrogate U+D800 */
        "\xed\xbf\xbf",     /* surrogate U+DFFF */
        "\xf4\x90\x80\x80", /* U+110000 */
        "\xf8\x88\x80\x80\x80", "\xfe", "\xff"};
    for (size_t i = 0; i < sizeof good / sizeof good[0]; i++) {
        CHECKF(za_validate_prop_string(good[i]) == ZA_OK, "good[%u]", (unsigned)i);
        CHECKF(encode_string(good[i]) == ZA_OK, "good[%u]", (unsigned)i);
    }
    for (size_t i = 0; i < sizeof bad / sizeof bad[0]; i++) {
        CHECKF(za_validate_prop_string(bad[i]) == ZA_ERR_INVALID_FORMAT, "bad[%u]", (unsigned)i);
        CHECKF(encode_string(bad[i]) == ZA_ERR_INVALID_FORMAT, "bad[%u]", (unsigned)i);
    }
    CHECK(za_validate_prop_string(NULL) == ZA_ERR_INVALID_ARG);

    /* 64 bytes are the limit, not 64 characters. */
    char text[70];
    size_t pos = 0;
    for (int i = 0; i < 21; i++) {
        memcpy(text + pos, "\xe6\x97\xa5", 3);
        pos += 3;
    }
    text[pos++] = 'x';
    text[pos] = '\0';
    CHECK(za_validate_prop_string(text) == ZA_OK);
    text[pos++] = 'y';
    text[pos] = '\0';
    CHECK(za_validate_prop_string(text) == ZA_ERR_TOO_LONG);
}

/* ---------------------------------------------------------------- encoding */

static void test_numbers(void)
{
    static const struct {
        double value;
        const char *text;
    } cases[] = {{0.0, "0"},
                 {-0.0, "0"},
                 {1, "1"},
                 {-1, "-1"},
                 {10, "10"},
                 {64200, "64200"},
                 {-273.15, "-273.15"},
                 {0.1, "0.1"},
                 {0.1 + 0.2, "0.30000000000000004"},
                 {1.0 / 3.0, "0.3333333333333333"},
                 {0.000001, "0.000001"},
                 {0.00000123, "0.00000123"},
                 {1e-7, "1e-7"},
                 {-1.5e-9, "-1.5e-9"},
                 {1e20, "100000000000000000000"},
                 {123456789012345680000.0, "123456789012345680000"},
                 {1e21, "1e+21"},
                 {-1.25e30, "-1.25e+30"},
                 {1e100, "1e+100"},
                 {4294967296.5, "4294967296.5"},
                 {9007199254740992.0, "9007199254740992"},
                 {1152921504606846976.0, "1152921504606847000"},
                 {5e-324, "5e-324"},
                 {2.225073858507201e-308, "2.225073858507201e-308"},
                 {DBL_MIN, "2.2250738585072014e-308"},
                 {DBL_MAX, "1.7976931348623157e+308"},
                 {1e23, "1e+23"},
                 {9.5367431640625e-7, "9.5367431640625e-7"},
                 /* Halfway between two shortest candidates: the even digit. */
                 {1125899906842624.25, "1125899906842624.2"},
                 {1125899906842624.75, "1125899906842624.8"},
                 {9.8813129168249309e-324, "1e-323"},
                 /* 2^-44: below a power of two the gap is half as wide, so the
                  * nearest 16 digits (...801) do not round-trip. */
                 {1.0 / 17592186044416.0, "5.684341886080802e-14"}};
    for (size_t i = 0; i < sizeof cases / sizeof cases[0]; i++) {
        za_prop prop = za_prop_num("n", cases[i].value);
        char want[80];
        snprintf(want, sizeof want, "\"props\":{\"n\":%s}}]}", cases[i].text);
        CHECK(encode_props(&prop, 1, NULL) == ZA_OK);
        CHECKF(strstr(output, want) != NULL, "want %s in %s", want, output);
    }
    const double not_finite[] = {NAN, INFINITY, -INFINITY};
    for (int i = 0; i < 3; i++) {
        za_prop prop = za_prop_num("n", not_finite[i]);
        CHECK(encode_props(&prop, 1, NULL) == ZA_ERR_NOT_FINITE);
    }
}

/* A game may switch to a locale with a decimal comma. */
static void test_numbers_ignore_the_locale(void)
{
    static const char *const names[] = {"de_DE.UTF-8", "de_DE.utf8", "German_Germany.1252", "de-DE"};
    const char *used = NULL;
    for (size_t i = 0; i < 4 && used == NULL; i++) {
        used = setlocale(LC_ALL, names[i]);
    }
    za_prop prop = za_prop_num("n", 59.5);
    CHECK(encode_props(&prop, 1, NULL) == ZA_OK);
    CHECK(strstr(output, "{\"n\":59.5}") != NULL);
    printf("     locale: %s\n", used != NULL ? used : "no German locale installed");
    setlocale(LC_ALL, "C");
}

static void test_props(void)
{
    za_prop props[17];
    char keys[17][4];
    for (int i = 0; i < 17; i++) {
        snprintf(keys[i], sizeof keys[i], "k%c", 'a' + i);
        props[i] = za_prop_bool(keys[i], i % 2 == 0);
    }
    CHECK(encode_props(props, 16, NULL) == ZA_OK);
    CHECK(encode_props(props, 17, NULL) == ZA_ERR_TOO_MANY_PROPS);
    CHECK(encode_props(NULL, 1, NULL) == ZA_ERR_INVALID_ARG);
    CHECK(encode_props(props, 0, NULL) == ZA_OK);
    CHECK(strstr(output, "props") == NULL);

    props[3].key = "ka";
    CHECK(encode_props(props, 4, NULL) == ZA_ERR_INVALID_FORMAT); /* repeated key */
    props[3].key = NULL;
    CHECK(encode_props(props, 4, NULL) == ZA_ERR_INVALID_ARG);
    props[3] = za_prop_str("s", NULL);
    CHECK(encode_props(props, 4, NULL) == ZA_ERR_INVALID_ARG);
    props[3] = za_prop_bool("b", true);
    props[3].kind = (za_prop_kind)7;
    CHECK(encode_props(props, 4, NULL) == ZA_ERR_INVALID_ARG);

    /* Byte order: '-' < '.' < digits < '_' < letters. */
    za_prop order[] = {za_prop_num("ab", 1), za_prop_num("a_", 2), za_prop_num("a0", 3),
                       za_prop_num("a.", 4), za_prop_num("a-", 5), za_prop_num("a", 6)};
    CHECK(encode_props(order, 6, NULL) == ZA_OK);
    CHECK(strstr(output, "{\"a\":6,\"a-\":5,\"a.\":4,\"a0\":3,\"a_\":2,\"ab\":1}") != NULL);
}

static void test_batch_rules(void)
{
    za_event events[51];
    for (int i = 0; i < 51; i++) {
        za_event event = {i + 1, "e", 0, NULL, 0};
        events[i] = event;
    }
    za_batch batch = {SESSION, "", ZA_OS_LINUX, events, 50};
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_OK);
    batch.event_count = 51;
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_ERR_OUT_OF_RANGE);
    batch.event_count = 0;
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_ERR_OUT_OF_RANGE);
    batch.event_count = 2;
    batch.events = NULL;
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_ERR_INVALID_ARG);
    batch.events = events;

    events[1].seq = 1; /* repeated */
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_ERR_OUT_OF_RANGE);
    events[1].seq = INT32_MAX; /* a gap is fine */
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_OK);
    events[0].seq = 0;
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_ERR_OUT_OF_RANGE);
    events[0].seq = 1;
    events[0].elapsed_ms = ZA_MAX_ELAPSED_MS;
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_OK);
    events[0].elapsed_ms++;
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_ERR_OUT_OF_RANGE);
    events[0].elapsed_ms = -1;
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_ERR_OUT_OF_RANGE);
    events[0].elapsed_ms = 0;

    batch.game_version = NULL; /* the same as "" */
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_OK);
    CHECK(strstr(output, "\"game_version\":\"\"") != NULL);
    batch.session_id = NULL;
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_ERR_INVALID_ARG);
    CHECK(za_encode_batch(NULL, output, sizeof output, NULL) == ZA_ERR_INVALID_ARG);
}

static void test_os_families(void)
{
    static const char *const names[] = {"windows", "linux", "macos", "android",
                                        "ios",     "web",   "other"};
    za_event event = {1, "e", 0, NULL, 0};
    za_batch batch = {SESSION, "", ZA_OS_AUTO, &event, 1};
#if defined(_WIN32)
    const char *own = "\"os_family\":\"windows\"";
#elif defined(__APPLE__)
    const char *own = "\"os_family\":\"macos\"";
#elif defined(__linux__)
    const char *own = "\"os_family\":\"linux\"";
#else
    const char *own = "\"os_family\":\"other\"";
#endif
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_OK);
    CHECK(strstr(output, own) != NULL);
    for (int i = 0; i < 7; i++) {
        char want[40];
        snprintf(want, sizeof want, "\"os_family\":\"%s\"", names[i]);
        batch.os_family = (za_os_family)(ZA_OS_WINDOWS + i);
        CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_OK);
        CHECKF(strstr(output, want) != NULL, "%s", names[i]);
    }
    batch.os_family = (za_os_family)8;
    CHECK(za_encode_batch(&batch, output, sizeof output, NULL) == ZA_ERR_INVALID_ARG);
}

static void test_batch_size_and_buffers(void)
{
    /* One byte more than valid_max_size.json, which has exactly 64 KiB. */
    size_t len = 0;
    char *text = read_fixture("valid_max_size.json", &len);
    json *body = text != NULL ? json_parse(text) : NULL;
    CHECK(json_to_batch(body, &decoded));
    decoded.batch.game_version = "1.0.00";
    CHECK(za_encode_batch(&decoded.batch, output, sizeof output, &len) == ZA_ERR_TOO_LARGE);
    CHECK(len == ZA_MAX_BATCH_BYTES + 1);
    CHECK(za_encode_batch(&decoded.batch, NULL, 0, &len) == ZA_ERR_TOO_LARGE);
    json_free(body);
    free(text);

    /* A buffer of the exact size, on the heap so that ASan sees any overrun. */
    za_event event = {1, "e", 0, NULL, 0};
    za_batch batch = {SESSION, "", ZA_OS_WEB, &event, 1};
    CHECK(za_encode_batch(&batch, NULL, 0, &len) == ZA_OK);
    char *exact = malloc(len + 1);
    char *short_one = malloc(len);
    if (exact == NULL || short_one == NULL) {
        abort();
    }
    size_t needed = 0;
    CHECK(za_encode_batch(&batch, exact, len + 1, &needed) == ZA_OK);
    CHECK(needed == len && strlen(exact) == len);
    CHECK(za_encode_batch(&batch, short_one, len, &needed) == ZA_ERR_TOO_LARGE);
    CHECK(needed == len);
    CHECK(za_encode_batch(&batch, NULL, 5, &needed) == ZA_ERR_INVALID_ARG);
    free(exact);
    free(short_one);
}

void run_wire_tests(void)
{
    RUN(test_valid_fixtures_encode_byte_for_byte);
    RUN(test_hand_written_batch);
    RUN(test_accept_cases_encode_canonically);
    RUN(test_invalid_cases_are_refused);
    RUN(test_public_key);
    RUN(test_names_and_keys);
    RUN(test_game_version);
    RUN(test_prop_strings);
    RUN(test_numbers);
    RUN(test_numbers_ignore_the_locale);
    RUN(test_props);
    RUN(test_batch_rules);
    RUN(test_os_families);
    RUN(test_batch_size_and_buffers);
}
