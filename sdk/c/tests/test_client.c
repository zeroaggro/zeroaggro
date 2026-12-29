/* The client's behaviour, observed through a mock transport. */
#include "json.h"
#include "test.h"
#include "za_platform.h"

#include <stdlib.h>
#include <string.h>

#define KEY "za_pub_0123456789abcdef0123456789abcdef"
#define NEVER 3600000u /* an interval that does not elapse in a test */
#define MAX_REQUESTS 2048

/* A transport that records every request and answers with `status`. */
typedef struct mock {
    za_mutex mutex;
    za_cond changed;
    json *bodies[MAX_REQUESTS];
    size_t lengths[MAX_REQUESTS];
    int started;  /* requests that arrived */
    int finished; /* requests that were answered */
    int status;
    bool blocked; /* hold requests until mock_set() clears it */
    bool hang;    /* answer nothing until the timeout is over */
    uint32_t delay_ms; /* sleep before returning `status` */
    int bad;      /* requests with a wrong URL, header or body */
    uint32_t last_timeout;
    uint32_t min_timeout;
} mock;

/* Whether body is exactly the canonical encoding of a valid batch. */
static bool is_canonical(const json *parsed, const char *body, size_t len)
{
    json_batch *batch = malloc(sizeof *batch);
    char *again = malloc(ZA_MAX_BATCH_BYTES + 1);
    if (batch == NULL || again == NULL) {
        abort();
    }
    size_t again_len = 0;
    bool ok = json_to_batch(parsed, batch) &&
              za_encode_batch(&batch->batch, again, ZA_MAX_BATCH_BYTES + 1, &again_len) == ZA_OK &&
              again_len == len && memcmp(again, body, len) == 0;
    free(batch);
    free(again);
    return ok;
}

static int mock_post(const char *url, const char *auth_header, const char *body, size_t body_len,
                     uint32_t timeout_ms, void *userdata)
{
    mock *m = userdata;
    json *parsed = json_parse(body);
    bool ok = strcmp(url, "https://example.test/ingest") == 0 &&
              strcmp(auth_header, "Bearer " KEY) == 0 && body_len <= ZA_MAX_BATCH_BYTES &&
              strlen(body) == body_len && is_canonical(parsed, body, body_len);
    za_mutex_lock(&m->mutex);
    if (!ok || m->started == MAX_REQUESTS) {
        m->bad++;
    }
    if (m->started < MAX_REQUESTS) {
        m->lengths[m->started] = body_len;
        m->bodies[m->started++] = parsed;
    } else {
        json_free(parsed);
    }
    m->last_timeout = timeout_ms;
    if (m->min_timeout == 0 || timeout_ms < m->min_timeout) {
        m->min_timeout = timeout_ms;
    }
    za_cond_signal(&m->changed);
    while (m->blocked) {
        za_cond_wait_ms(&m->changed, &m->mutex, 5);
    }
    int status = m->status;
    bool hang = m->hang;
    uint32_t delay_ms = m->delay_ms;
    za_mutex_unlock(&m->mutex);
    if (hang) {
        test_sleep_ms(timeout_ms);
        status = -1;
    } else if (delay_ms > 0) {
        test_sleep_ms(delay_ms);
    }
    za_mutex_lock(&m->mutex);
    m->finished++;
    za_cond_signal(&m->changed);
    za_mutex_unlock(&m->mutex);
    return status;
}

static mock *mock_new(void)
{
    mock *m = calloc(1, sizeof *m);
    if (m == NULL) {
        abort();
    }
    za_mutex_init(&m->mutex);
    za_cond_init(&m->changed);
    m->status = 204;
    return m;
}

/* Call after za_client_destroy(). Checks that every request was well-formed. */
static void mock_free(mock *m)
{
    CHECKF(m->bad == 0, "%d malformed requests", m->bad);
    for (int i = 0; i < m->started; i++) {
        json_free(m->bodies[i]);
    }
    za_cond_destroy(&m->changed);
    za_mutex_destroy(&m->mutex);
    free(m);
}

static void mock_set(mock *m, int status, bool blocked)
{
    za_mutex_lock(&m->mutex);
    m->status = status;
    m->blocked = blocked;
    za_cond_signal(&m->changed);
    za_mutex_unlock(&m->mutex);
}

/* Waits until `started` requests arrived and `finished` were answered. */
static bool mock_wait(mock *m, int started, int finished)
{
    int64_t end = za_now_ms() + 10000;
    za_mutex_lock(&m->mutex);
    while ((m->started < started || m->finished < finished) && za_now_ms() < end) {
        za_cond_wait_ms(&m->changed, &m->mutex, 50);
    }
    bool ok = m->started >= started && m->finished >= finished;
    za_mutex_unlock(&m->mutex);
    CHECKF(ok, "timed out waiting for %d requests", started);
    return ok;
}

static int mock_count(mock *m)
{
    za_mutex_lock(&m->mutex);
    int n = m->started;
    za_mutex_unlock(&m->mutex);
    return n;
}

/* Request i, or NULL if it has not arrived. */
static const json *mock_body(mock *m, int i)
{
    za_mutex_lock(&m->mutex);
    const json *body = i >= 0 && i < m->started ? m->bodies[i] : NULL;
    za_mutex_unlock(&m->mutex);
    return body;
}

/* A client that sends only when told to, or when its queue is full. */
static za_options test_options(mock *m)
{
    za_options opts = za_options_default(KEY, "1.2.3");
    opts.endpoint = "https://example.test/ingest";
    opts.os_family = ZA_OS_LINUX;
    opts.flush_interval_ms = NEVER;
    opts.heartbeat_interval_ms = NEVER;
    opts.http_post = mock_post;
    opts.http_userdata = m;
    return opts;
}

static za_client *new_client(const za_options *opts)
{
    za_client *c = za_client_create(opts);
    if (c == NULL) {
        fprintf(stderr, "za_client_create failed\n");
        abort();
    }
    return c;
}

static za_client *accepted_client(mock *m)
{
    za_options opts = test_options(m);
    za_client *c = new_client(&opts);
    za_client_set_consent(c, ZA_CONSENT_ACCEPTED);
    return c;
}

static const char *text_of(const json *object, const char *key)
{
    const json *v = json_get(object, key);
    return v != NULL && v->text != NULL ? v->text : "";
}

static double number_of(const json *object, const char *key)
{
    const json *v = json_get(object, key);
    return v != NULL && v->type == JSON_NUMBER ? v->number : -1;
}

static int event_count(const json *body)
{
    return (int)json_count(json_get(body, "events"));
}

/* Event i of a request, or NULL. */
static const json *event_at(const json *body, int i)
{
    const json *events = json_get(body, "events");
    const json *e = events != NULL ? events->child : NULL;
    while (e != NULL && i-- > 0) {
        e = e->next;
    }
    return e;
}

static bool event_is(const json *body, int i, const char *name)
{
    return strcmp(text_of(event_at(body, i), "name"), name) == 0;
}

static const json *props_at(const json *body, int i)
{
    return json_get(event_at(body, i), "props");
}

static bool has_prop(const json *body, int i, const char *key)
{
    return json_get(props_at(body, i), key) != NULL;
}

static bool prop_is(const json *body, int i, const char *key, const char *text)
{
    return strcmp(text_of(props_at(body, i), key), text) == 0;
}

static double prop_number(const json *body, int i, const char *key)
{
    return number_of(props_at(body, i), key);
}

/* ------------------------------------------------------------------- tests */

static void test_default_options(void)
{
    za_options opts = za_options_default(KEY, "1.0.0");
    CHECK(strcmp(opts.public_key, KEY) == 0);
    CHECK(strcmp(opts.game_version, "1.0.0") == 0);
    CHECK(strcmp(opts.endpoint, "https://in.zeroaggro.com/api/v1/analytics/ingest") == 0);
    CHECK(opts.os_family == ZA_OS_AUTO);
    CHECK(opts.flush_interval_ms == 30000 && opts.heartbeat_interval_ms == 60000);
    CHECK(opts.timeout_ms == 10000 && opts.max_queue_capacity == 256);
    CHECK(opts.http_post == NULL && opts.http_userdata == NULL);
}

static void test_create_checks_its_options(void)
{
    mock *m = mock_new();
    const za_options good = test_options(m);
    CHECK(za_client_create(NULL) == NULL);

    za_options opts = good;
    opts.public_key = NULL;
    CHECK(za_client_create(&opts) == NULL);
    opts.public_key = "za_pub_nope";
    CHECK(za_client_create(&opts) == NULL);
    opts = good;
    opts.game_version = " 1";
    CHECK(za_client_create(&opts) == NULL);
    opts = good;
    opts.os_family = (za_os_family)42;
    CHECK(za_client_create(&opts) == NULL);
    static const char *const endpoints[] = {"",         "example.test", "ftp://example.test/",
                                            "https://", "https:///x",   "https://a b/",
                                            "https://a/\r\nX: y"};
    for (size_t i = 0; i < sizeof endpoints / sizeof endpoints[0]; i++) {
        opts = good;
        opts.endpoint = endpoints[i];
        CHECKF(za_client_create(&opts) == NULL, "%s", endpoints[i]);
    }

    /* Zero and NULL select the defaults. */
    za_options minimal;
    memset(&minimal, 0, sizeof minimal);
    minimal.public_key = KEY;
    minimal.http_post = mock_post;
    minimal.http_userdata = m;
    za_client *c = za_client_create(&minimal);
    CHECK(c != NULL);
    za_client_destroy(c);
    CHECK(mock_count(m) == 0);
    mock_free(m);
}

static void test_null_client_is_safe(void)
{
    za_client_destroy(NULL);
    za_client_flush(NULL);
    za_client_set_consent(NULL, ZA_CONSENT_ACCEPTED);
    CHECK(za_client_get_consent(NULL) == ZA_CONSENT_UNDECIDED);
    CHECK(za_client_track(NULL, "e", NULL, 0) == ZA_ERR_INVALID_ARG);
    CHECK(za_client_level_start(NULL, "1", 1, NULL, 0) == ZA_ERR_INVALID_ARG);
    CHECK(za_client_level_end(NULL, "1", ZA_OUTCOME_PASS, 0, 1, NULL, 0) == ZA_ERR_INVALID_ARG);
}

static void test_nothing_is_sent_without_consent(void)
{
    mock *m = mock_new();
    za_options opts = test_options(m);
    opts.flush_interval_ms = 5;
    opts.heartbeat_interval_ms = 5;
    za_client *c = new_client(&opts);
    CHECK(za_client_get_consent(c) == ZA_CONSENT_UNDECIDED);
    for (int round = 0; round < 2; round++) {
        CHECK(za_client_track(c, "e", NULL, 0) == ZA_OK);
        CHECK(za_client_level_start(c, "1-1", 1, NULL, 0) == ZA_OK);
        CHECK(za_client_level_end(c, "1-1", ZA_OUTCOME_FAIL, -1, 0, NULL, 0) == ZA_OK);
        CHECK(za_client_track(c, "BAD", NULL, 0) == ZA_ERR_INVALID_FORMAT); /* still checked */
        za_client_flush(c);
        test_sleep_ms(40);
        za_client_set_consent(c, ZA_CONSENT_DECLINED);
        CHECK(za_client_get_consent(c) == ZA_CONSENT_DECLINED);
    }
    za_client_destroy(c);
    CHECK(mock_count(m) == 0);
    mock_free(m);
}

static void test_session_start_and_end(void)
{
    mock *m = mock_new();
    za_client *c = accepted_client(m);
    CHECK(za_client_get_consent(c) == ZA_CONSENT_ACCEPTED);
    za_client_set_consent(c, ZA_CONSENT_ACCEPTED); /* no second session */
    za_client_flush(c);
    mock_wait(m, 1, 1);
    const json *first = mock_body(m, 0);
    CHECK(strcmp(text_of(first, "game_version"), "1.2.3") == 0);
    CHECK(strcmp(text_of(first, "os_family"), "linux") == 0);
    /* mock_post has re-encoded the body, which checks the UUID's form. */
    CHECK(strlen(text_of(first, "session_id")) == 36);
    CHECK(event_count(first) == 1);
    CHECK(event_is(first, 0, "session.start"));
    CHECK(number_of(event_at(first, 0), "seq") == 1);
    CHECK(number_of(event_at(first, 0), "elapsed_ms") == 0);
    CHECK(props_at(first, 0) == NULL);

    test_sleep_ms(30);
    za_client_destroy(c);
    CHECK(mock_count(m) == 2);
    const json *last = mock_body(m, 1);
    CHECK(event_count(last) == 1);
    CHECK(event_is(last, 0, "session.end"));
    CHECK(number_of(event_at(last, 0), "seq") == 2);
    CHECK(prop_number(last, 0, "duration_ms") >= 25);
    CHECK(prop_number(last, 0, "duration_ms") == number_of(event_at(last, 0), "elapsed_ms"));
    CHECK(strcmp(text_of(last, "session_id"), text_of(first, "session_id")) == 0);
    mock_free(m);
}

static void test_levels(void)
{
    mock *m = mock_new();
    za_client *c = accepted_client(m); /* event 0 */
    char level[] = "1-1";
    za_prop extra[] = {za_prop_str("difficulty", "hard")};
    /* 1 */ CHECK(za_client_level_start(c, level, 3, extra, 1) == ZA_OK);
    level[2] = '9'; /* the client has copied the name */
    /* 2 */ CHECK(za_client_level_start(c, "1-2", 0, NULL, 0) == ZA_OK);
    test_sleep_ms(30);
    /* 3 */ CHECK(za_client_level_end(c, "1-1", ZA_OUTCOME_PASS, -1, 0, extra, 1) == ZA_OK);
    /* 4 */ CHECK(za_client_level_end(c, "1-2", ZA_OUTCOME_FAIL, 77, 5, NULL, 0) == ZA_OK);
    /* Neither is open any more, so nothing is known about them. */
    /* 5 */ CHECK(za_client_level_end(c, "1-1", ZA_OUTCOME_ABANDON, -1, 0, extra, 1) == ZA_OK);
    /* 6 */ CHECK(za_client_level_end(c, "1-1", ZA_OUTCOME_ABANDON, 0, 0, NULL, 0) == ZA_OK);
    /* Starting again replaces the first start. */
    /* 7 */ CHECK(za_client_level_start(c, "2", 1, NULL, 0) == ZA_OK);
    /* 8 */ CHECK(za_client_level_start(c, "2", 2, NULL, 0) == ZA_OK);
    /* 9 */ CHECK(za_client_level_end(c, "2", ZA_OUTCOME_PASS, -1, 0, NULL, 0) == ZA_OK);
    za_client_destroy(c);

    const json *b = mock_body(m, 0);
    CHECK(event_count(b) == 11);
    CHECK(event_is(b, 1, "level.start") && event_is(b, 3, "level.end"));
    CHECK(prop_is(b, 1, "level", "1-1") && prop_is(b, 1, "difficulty", "hard"));
    CHECK(prop_number(b, 1, "attempt") == 3);
    CHECK(prop_number(b, 2, "attempt") == 1);
    CHECK(prop_is(b, 3, "level", "1-1") && prop_is(b, 3, "difficulty", "hard"));
    CHECK(prop_is(b, 3, "outcome", "pass") && prop_number(b, 3, "attempt") == 3);
    CHECK(prop_number(b, 3, "duration_ms") >= 25 && prop_number(b, 3, "duration_ms") < 5000);
    CHECK(prop_is(b, 4, "outcome", "fail"));
    CHECK(prop_number(b, 4, "attempt") == 5 && prop_number(b, 4, "duration_ms") == 77);
    CHECK(prop_is(b, 5, "outcome", "abandon") && prop_is(b, 5, "difficulty", "hard"));
    CHECK(!has_prop(b, 5, "attempt") && !has_prop(b, 5, "duration_ms"));
    CHECK(!has_prop(b, 6, "attempt") && prop_number(b, 6, "duration_ms") == 0);
    CHECK(prop_number(b, 9, "attempt") == 2 && prop_number(b, 9, "duration_ms") >= 0);
    mock_free(m);
}

static void test_open_levels_are_bounded(void)
{
    mock *m = mock_new();
    za_client *c = accepted_client(m);
    char level[16];
    for (int i = 0; i < 65; i++) {
        snprintf(level, sizeof level, "l%d", i);
        CHECK(za_client_level_start(c, level, 1, NULL, 0) == ZA_OK);
    }
    CHECK(za_client_level_end(c, "l0", ZA_OUTCOME_PASS, -1, 0, NULL, 0) == ZA_OK);
    CHECK(za_client_level_end(c, "l1", ZA_OUTCOME_PASS, -1, 0, NULL, 0) == ZA_OK);
    CHECK(za_client_level_end(c, "l64", ZA_OUTCOME_PASS, -1, 0, NULL, 0) == ZA_OK);
    za_client_destroy(c);
    const json *last = mock_body(m, mock_count(m) - 1);
    int n = event_count(last);
    CHECK(prop_is(last, n - 4, "level", "l0") && !has_prop(last, n - 4, "attempt")); /* forgotten */
    CHECK(prop_is(last, n - 3, "level", "l1") && has_prop(last, n - 3, "attempt"));
    CHECK(prop_is(last, n - 2, "level", "l64") && has_prop(last, n - 2, "attempt"));
    mock_free(m);
}

static void test_tracking_errors_queue_nothing(void)
{
    mock *m = mock_new();
    za_client *c = accepted_client(m);
    za_prop many[17];
    char keys[17][4];
    for (int i = 0; i < 17; i++) {
        snprintf(keys[i], sizeof keys[i], "k%c", 'a' + i);
        many[i] = za_prop_num(keys[i], i);
    }
    char long_level[66];
    memset(long_level, 'x', 65);
    long_level[65] = '\0';
    za_prop level = za_prop_str("level", "other");
    za_prop infinite = za_prop_num("n", 1e308 * 10);

    CHECK(za_client_track(c, NULL, NULL, 0) == ZA_ERR_INVALID_ARG);
    CHECK(za_client_track(c, "Bad", NULL, 0) == ZA_ERR_INVALID_FORMAT);
    CHECK(za_client_track(c, "e", NULL, 3) == ZA_ERR_INVALID_ARG);
    CHECK(za_client_track(c, "e", many, 17) == ZA_ERR_TOO_MANY_PROPS);
    CHECK(za_client_track(c, "e", &infinite, 1) == ZA_ERR_NOT_FINITE);
    CHECK(za_client_level_start(c, NULL, 1, NULL, 0) == ZA_ERR_INVALID_ARG);
    CHECK(za_client_level_start(c, long_level, 1, NULL, 0) == ZA_ERR_TOO_LONG);
    CHECK(za_client_level_start(c, "a\nb", 1, NULL, 0) == ZA_ERR_INVALID_FORMAT);
    CHECK(za_client_level_start(c, "1", 1, NULL, 1) == ZA_ERR_INVALID_ARG);
    CHECK(za_client_level_start(c, "1", 1, many, 15) == ZA_ERR_TOO_MANY_PROPS);
    CHECK(za_client_level_start(c, "1", 1, &level, 1) == ZA_ERR_INVALID_FORMAT); /* repeated */
    CHECK(za_client_level_end(c, NULL, ZA_OUTCOME_PASS, 0, 1, NULL, 0) == ZA_ERR_INVALID_ARG);
    CHECK(za_client_level_end(c, "1", (za_outcome)3, 0, 1, NULL, 0) == ZA_ERR_INVALID_ARG);
    CHECK(za_client_level_end(c, "1", ZA_OUTCOME_PASS, 0, 1, many, 13) == ZA_ERR_TOO_MANY_PROPS);
    CHECK(za_client_level_end(c, "1", ZA_OUTCOME_PASS, 0, 1, many, SIZE_MAX) ==
          ZA_ERR_TOO_MANY_PROPS);

    CHECK(za_client_track(c, "e", many, 16) == ZA_OK);
    CHECK(za_client_level_start(c, "1", 1, many, 14) == ZA_OK);
    CHECK(za_client_level_end(c, "1", ZA_OUTCOME_PASS, 0, 1, many, 12) == ZA_OK);
    za_client_destroy(c);
    CHECK(event_count(mock_body(m, 0)) == 5); /* these three, session.start and .end */
    mock_free(m);
}

static void test_revoking_wipes_everything(void)
{
    mock *m = mock_new();
    za_client *c = accepted_client(m);
    za_client_flush(c);
    mock_wait(m, 1, 1);
    za_client_level_start(c, "1-1", 4, NULL, 0);
    za_client_track(c, "secret", NULL, 0);
    za_client_set_consent(c, ZA_CONSENT_DECLINED);
    CHECK(za_client_get_consent(c) == ZA_CONSENT_DECLINED);
    za_client_track(c, "secret", NULL, 0);
    za_client_flush(c);
    test_sleep_ms(30);
    CHECK(mock_count(m) == 1);

    za_client_set_consent(c, ZA_CONSENT_ACCEPTED);
    za_client_level_end(c, "1-1", ZA_OUTCOME_PASS, -1, 0, NULL, 0);
    za_client_flush(c);
    mock_wait(m, 2, 2);
    const json *body = mock_body(m, 1);
    CHECK(strcmp(text_of(body, "session_id"), text_of(mock_body(m, 0), "session_id")) != 0);
    CHECK(event_count(body) == 2);
    CHECK(event_is(body, 0, "session.start") && event_is(body, 1, "level.end"));
    CHECK(number_of(event_at(body, 0), "seq") == 1);
    CHECK(!has_prop(body, 1, "attempt")); /* the start is forgotten, too */

    za_client_track(c, "secret", NULL, 0);
    za_client_set_consent(c, ZA_CONSENT_UNDECIDED);
    CHECK(za_client_get_consent(c) == ZA_CONSENT_UNDECIDED);
    za_client_set_consent(c, (za_consent)17); /* an unknown value never means consent */
    CHECK(za_client_get_consent(c) == ZA_CONSENT_DECLINED);
    za_client_destroy(c); /* no session, so no session.end */
    CHECK(mock_count(m) == 2);
    mock_free(m);
}

/* The answer to an old session's request must not touch the new session. */
static void test_new_session_during_a_request(void)
{
    mock *m = mock_new();
    mock_set(m, 401, true);
    za_client *c = accepted_client(m);
    za_client_flush(c);
    mock_wait(m, 1, 0);
    za_client_set_consent(c, ZA_CONSENT_DECLINED);
    za_client_set_consent(c, ZA_CONSENT_ACCEPTED);
    mock_set(m, 401, false);
    mock_wait(m, 1, 1);
    mock_set(m, 204, false);
    za_client_destroy(c);
    CHECK(mock_count(m) == 2);
    CHECK(event_is(mock_body(m, 1), 0, "session.start"));
    CHECK(event_is(mock_body(m, 1), 1, "session.end"));
    mock_free(m);
}

static void test_401_stops_the_session(void)
{
    mock *m = mock_new();
    mock_set(m, 401, true);
    za_client *c = accepted_client(m);
    za_client_flush(c);
    mock_wait(m, 1, 0);
    za_client_track(c, "queued", NULL, 0); /* wiped with the session */
    mock_set(m, 401, false);
    mock_wait(m, 1, 1);
    test_sleep_ms(50); /* the client handles the answer after the mock returned it */
    CHECK(za_client_track(c, "late", NULL, 0) == ZA_OK);
    za_client_set_consent(c, ZA_CONSENT_ACCEPTED); /* unchanged: no new session */
    za_client_flush(c);
    test_sleep_ms(30);
    CHECK(za_client_get_consent(c) == ZA_CONSENT_ACCEPTED);
    za_client_destroy(c);
    CHECK(mock_count(m) == 1);
    mock_free(m);
}

static void test_failed_batches_are_dropped(void)
{
    static const int statuses[] = {429, 400, 413, 415, 500, 503, 302, 0, -1};
    for (size_t i = 0; i < sizeof statuses / sizeof statuses[0]; i++) {
        mock *m = mock_new();
        mock_set(m, statuses[i], false);
        za_client *c = accepted_client(m);
        za_client_flush(c);
        mock_wait(m, 1, 1);
        mock_set(m, 204, false);
        test_sleep_ms(20); /* so that the failure is handled before the shutdown */
        za_client_track(c, "next", NULL, 0);
        za_client_destroy(c);
        CHECKF(mock_count(m) == 2, "status %d", statuses[i]);
        const json *body = mock_body(m, 1);
        CHECKF(event_is(body, 0, "next") && event_is(body, 1, "session.end"), "status %d",
               statuses[i]);
        CHECK(number_of(event_at(body, 0), "seq") == 2);
        mock_free(m);
    }
}

static void unblock_later(void *arg)
{
    mock *m = arg;
    test_sleep_ms(100);
    mock_set(m, m->status, false);
}

static void test_shutdown_gives_up_after_a_failure(void)
{
    static const int statuses[] = {503, 429, -1};
    for (size_t i = 0; i < 3; i++) {
        mock *m = mock_new();
        mock_set(m, statuses[i], true);
        za_client *c = accepted_client(m);
        za_client_flush(c);
        mock_wait(m, 1, 0);
        for (int n = 0; n < 200; n++) {
            za_client_track(c, "e", NULL, 0);
        }
        za_thread thread;
        CHECK(za_thread_start(&thread, unblock_later, m));
        za_client_destroy(c); /* the failure arrives while this waits */
        za_thread_join(thread);
        CHECKF(mock_count(m) == 1, "%d requests", mock_count(m));
        mock_free(m);
    }
}

static void test_shutdown_is_bounded(void)
{
    mock *m = mock_new();
    m->hang = true;
    za_options opts = test_options(m);
    opts.timeout_ms = 150;
    za_client *c = new_client(&opts);
    za_client_set_consent(c, ZA_CONSENT_ACCEPTED);
    za_client_flush(c);
    mock_wait(m, 1, 0);
    for (int i = 0; i < 200; i++) {
        za_client_track(c, "e", NULL, 0);
    }
    int64_t start = za_now_ms();
    za_client_destroy(c);
    int64_t took = za_now_ms() - start;
    CHECKF(took < 1000, "took %d ms", (int)took);
    CHECK(m->last_timeout <= 150);
    mock_free(m);
}

/* Even when every shutdown batch succeeds (204), the shutdown deadline bounds
 * each request's timeout and stops draining once the budget runs out. */
static void test_shutdown_deadline_stops_draining(void)
{
    mock *m = mock_new();
    m->delay_ms = 55;
    mock_set(m, 204, true);
    za_options opts = test_options(m);
    opts.timeout_ms = 120;
    opts.max_queue_capacity = 400;
    za_client *c = new_client(&opts);
    za_client_set_consent(c, ZA_CONSENT_ACCEPTED);
    za_client_flush(c);
    mock_wait(m, 1, 0); /* session.start is in flight */
    for (int i = 0; i < 300; i++) {
        CHECK(za_client_track(c, "e", NULL, 0) == ZA_OK);
    }
    int64_t start = za_now_ms();
    mock_set(m, 204, false);
    za_client_destroy(c);
    int64_t took = za_now_ms() - start;
    CHECKF(took < 600, "took %d ms", (int)took);
    /* 300 events would need 7 batches (incl. session.start/end); the 120 ms
     * deadline must cut draining short and shrink the request timeout. */
    CHECKF(mock_count(m) >= 2 && mock_count(m) < 7, "%d batches sent", mock_count(m));
    CHECKF(m->min_timeout < opts.timeout_ms, "min_timeout=%u", m->min_timeout);
    mock_free(m);
}

static void test_full_queue_drops_the_oldest(void)
{
    mock *m = mock_new();
    mock_set(m, 204, true);
    za_options opts = test_options(m);
    opts.max_queue_capacity = 10;
    za_client *c = new_client(&opts);
    za_client_set_consent(c, ZA_CONSENT_ACCEPTED);
    za_client_flush(c);
    mock_wait(m, 1, 0); /* session.start is on its way, seq 1 */
    for (int i = 2; i <= 31; i++) {
        za_prop prop = za_prop_num("i", i);
        CHECK(za_client_track(c, "e", &prop, 1) == ZA_OK);
    }
    mock_set(m, 204, false);
    mock_wait(m, 2, 2); /* a full queue is sent without a flush */
    za_client_destroy(c);
    const json *body = mock_body(m, 1);
    CHECK(event_count(body) == 10);
    for (int i = 0; i < 10; i++) {
        CHECK(number_of(event_at(body, i), "seq") == 22 + i);
        CHECK(prop_number(body, i, "i") == 22 + i);
    }
    mock_free(m);
}

static void test_batches_are_limited(void)
{
    mock *m = mock_new();
    za_client *c = accepted_client(m);
    char quotes[65];
    memset(quotes, '"', 64);
    quotes[64] = '\0';
    char keys[16][33];
    za_prop props[16];
    for (int i = 0; i < 16; i++) {
        memset(keys[i], 'a' + i, 32);
        keys[i][32] = '\0';
        props[i] = za_prop_str(keys[i], quotes);
    }
    /* 100 events of 2.7 KB, where the size limit applies, then small ones,
     * where the number of events does. */
    for (int i = 0; i < 100; i++) {
        CHECK(za_client_track(c, "big", props, 16) == ZA_OK);
    }
    for (int i = 0; i < 120; i++) {
        CHECK(za_client_track(c, "small", NULL, 0) == ZA_OK);
    }
    za_client_destroy(c);
    int next = 1, largest = 0;
    for (int i = 0; i < mock_count(m); i++) {
        const json *body = mock_body(m, i);
        int n = event_count(body);
        largest = n > largest ? n : largest;
        for (const json *e = event_at(body, 0); e != NULL; e = e->next) {
            CHECK(number_of(e, "seq") == next);
            next++;
        }
    }
    CHECKF(next == 223, "%d events arrived", next - 1);
    CHECKF(largest == 50, "largest batch: %d", largest);
    mock_free(m);
}

/* Exact 65,536-byte boundary: a batch of 65,536 bytes stays in one request,
 * while 65,537 bytes splits into two. */
static void test_batch_exact_64kib_boundary(void)
{
    char quotes[65];
    memset(quotes, '"', 64);
    quotes[64] = '\0';
    char keys[16][33];
    za_prop big_props[16];
    for (int i = 0; i < 16; i++) {
        memset(keys[i], 'a' + i, 32);
        keys[i][32] = '\0';
        big_props[i] = za_prop_str(keys[i], quotes);
    }

    /* Probe the exact encoded length of 24 big events (seq 2..25) in one batch. */
    size_t base_len = 0;
    {
        mock *probe = mock_new();
        za_options opts = test_options(probe);
        opts.os_family = ZA_OS_LINUX;
        za_client *c = new_client(&opts);
        za_client_set_consent(c, ZA_CONSENT_ACCEPTED);
        za_client_flush(c);
        mock_wait(probe, 1, 1); /* seq 1: session.start */
        for (int i = 0; i < 24; i++) {
            CHECK(za_client_track(c, "big", big_props, 16) == ZA_OK);
        }
        za_client_flush(c);
        mock_wait(probe, 2, 2);
        CHECK(event_count(mock_body(probe, 1)) == 24);
        base_len = probe->lengths[1];
        za_client_destroy(c);
        mock_free(probe);
    }
    CHECKF(base_len < ZA_MAX_BATCH_BYTES && ZA_MAX_BATCH_BYTES - base_len < 1500,
           "unexpected base_len=%zu", base_len);

    for (size_t overflow = 0; overflow <= 1; overflow++) {
        /* ,{"seq":26,"name":"p","elapsed_ms":0,"props":{}} = 48 bytes. */
        size_t need = (ZA_MAX_BATCH_BYTES - base_len) + overflow;
        za_prop pad_props[16];
        char pad_keys[16][33];
        char pad_vals[16][65];
        size_t prop_count = 0;
        size_t used = 48;
        while (used < need && prop_count < 16) {
            size_t sep = prop_count > 0 ? 1 : 0;
            size_t rem = need - used - sep; /* bytes left for "k":"v" (min 6, max 101) */
            size_t take = rem > 101 ? 101 : rem;
            if (rem > 101 && rem - 101 < 7) {
                take = rem - 7; /* leave exact 7 bytes for the next minimal prop */
            }
            size_t extra = take - 6;
            size_t val_len = extra > 64 ? 64 : extra;
            size_t key_len = 1 + (extra - val_len);
            pad_keys[prop_count][0] = (char)('a' + prop_count);
            for (size_t k = 1; k < key_len; k++) {
                pad_keys[prop_count][k] = 'k';
            }
            pad_keys[prop_count][key_len] = '\0';
            memset(pad_vals[prop_count], 'v', val_len);
            pad_vals[prop_count][val_len] = '\0';
            pad_props[prop_count] = za_prop_str(pad_keys[prop_count], pad_vals[prop_count]);
            used += sep + 5 + key_len + val_len;
            prop_count++;
        }
        CHECKF(used == need, "used=%zu need=%zu", used, need);

        bool matched = false;
        for (int attempt = 0; attempt < 3 && !matched; attempt++) {
            mock *m = mock_new();
            za_options opts = test_options(m);
            opts.os_family = ZA_OS_LINUX;
            za_client *c = new_client(&opts);
            za_client_set_consent(c, ZA_CONSENT_ACCEPTED);
            za_client_flush(c);
            mock_wait(m, 1, 1); /* seq 1 */
            for (int i = 0; i < 24; i++) {
                CHECK(za_client_track(c, "big", big_props, 16) == ZA_OK);
            }
            CHECK(za_client_track(c, "p", pad_props, prop_count) == ZA_OK);
            za_client_flush(c);
            mock_wait(m, overflow == 0 ? 2 : 3, overflow == 0 ? 2 : 3);
            bool all_single_digit = true;
            for (int r = 1; r < mock_count(m); r++) {
                for (const json *e = event_at(mock_body(m, r), 0); e != NULL; e = e->next) {
                    if (number_of(e, "elapsed_ms") >= 10) {
                        all_single_digit = false;
                    }
                }
            }
            if (all_single_digit) {
                matched = true;
                if (overflow == 0) {
                    CHECKF(mock_count(m) == 2, "expected 1 data batch, got %d", mock_count(m) - 1);
                    CHECKF(m->lengths[1] == ZA_MAX_BATCH_BYTES, "len=%zu", m->lengths[1]);
                } else {
                    CHECKF(mock_count(m) == 3, "expected 2 data batches, got %d", mock_count(m) - 1);
                    CHECK(m->lengths[1] < ZA_MAX_BATCH_BYTES);
                    CHECK(event_count(mock_body(m, 1)) == 24);
                    CHECK(event_count(mock_body(m, 2)) == 1);
                }
            }
            za_client_destroy(c);
            mock_free(m);
        }
        CHECK(matched);
    }
}

static void test_flush_interval(void)
{
    mock *m = mock_new();
    za_options opts = test_options(m);
    opts.flush_interval_ms = 40;
    za_client *c = new_client(&opts);
    int64_t start = za_now_ms();
    za_client_set_consent(c, ZA_CONSENT_ACCEPTED);
    mock_wait(m, 1, 1);
    CHECK(za_now_ms() - start >= 38);
    za_client_track(c, "e", NULL, 0);
    mock_wait(m, 2, 2);
    CHECK(event_is(mock_body(m, 1), 0, "e"));
    za_client_destroy(c);
    mock_free(m);
}

static void test_heartbeat_when_idle(void)
{
    mock *m = mock_new();
    za_options opts = test_options(m);
    opts.heartbeat_interval_ms = 25;
    za_client *c = new_client(&opts);
    za_client_set_consent(c, ZA_CONSENT_ACCEPTED);
    test_sleep_ms(220);
    za_client_destroy(c);
    const json *body = mock_body(m, 0);
    int n = event_count(body);
    CHECKF(n >= 3 && n <= 20, "%d events", n);
    for (int i = 1; i < n - 1; i++) {
        CHECK(event_is(body, i, "session.heartbeat"));
        CHECK(number_of(event_at(body, i), "elapsed_ms") >= 25 * i);
    }
    CHECK(event_is(body, n - 1, "session.end"));
    mock_free(m);
}

/* ------------------------------------------------------------- concurrency */

#define THREADS 8
#define EVENTS_PER_THREAD 500

/* CHECK is not atomic, so the threads count failures under the mock's mutex. */
typedef struct tracker {
    za_client *client;
    mock *m;
} tracker;

static void track_many(void *arg)
{
    tracker *t = arg;
    int failures = 0;
    for (int i = 0; i < EVENTS_PER_THREAD; i++) {
        za_prop prop = za_prop_num("i", i);
        failures += za_client_track(t->client, "e", &prop, 1) != ZA_OK;
        if (i % 100 == 0) {
            za_client_flush(t->client);
            failures += za_client_get_consent(t->client) != ZA_CONSENT_ACCEPTED;
        }
    }
    za_mutex_lock(&t->m->mutex);
    t->m->bad += failures;
    za_mutex_unlock(&t->m->mutex);
}

static void test_concurrent_tracking(void)
{
    mock *m = mock_new();
    za_options opts = test_options(m);
    opts.max_queue_capacity = 100000;
    za_client *c = new_client(&opts);
    za_client_set_consent(c, ZA_CONSENT_ACCEPTED);
    tracker t = {c, m};
    za_thread threads[THREADS];
    for (int i = 0; i < THREADS; i++) {
        CHECK(za_thread_start(&threads[i], track_many, &t));
    }
    for (int i = 0; i < THREADS; i++) {
        za_thread_join(threads[i]);
    }
    za_client_destroy(c);
    int next = 1;
    for (int i = 0; i < mock_count(m); i++) {
        for (const json *e = event_at(mock_body(m, i), 0); e != NULL; e = e->next) {
            CHECK(number_of(e, "seq") == next);
            next++;
        }
    }
    CHECKF(next == THREADS * EVENTS_PER_THREAD + 3, "%d events arrived", next - 1);
    mock_free(m);
}

static void track_levels(void *arg)
{
    za_client *c = arg;
    for (int i = 0; i < 300; i++) {
        za_client_level_start(c, "1-1", 1, NULL, 0);
        za_client_level_end(c, "1-1", ZA_OUTCOME_PASS, -1, 0, NULL, 0);
        za_client_flush(c);
    }
}

/* Consent changes while other threads track and the worker sends. Every body
 * must still belong to one session and be valid (mock_post checks that), and
 * seq must rise within each session. */
static void test_concurrent_consent_changes(void)
{
    mock *m = mock_new();
    za_client *c = accepted_client(m);
    za_thread threads[4];
    for (int i = 0; i < 4; i++) {
        CHECK(za_thread_start(&threads[i], track_levels, c));
    }
    for (int i = 0; i < 100; i++) {
        za_client_set_consent(c, i % 2 == 0 ? ZA_CONSENT_DECLINED : ZA_CONSENT_ACCEPTED);
        if (i % 10 == 0) {
            test_sleep_ms(1);
        }
    }
    for (int i = 0; i < 4; i++) {
        za_thread_join(threads[i]);
    }
    za_client_destroy(c);
    const char *session = "";
    double seq = 0;
    for (int i = 0; i < mock_count(m); i++) {
        const json *body = mock_body(m, i);
        if (strcmp(session, text_of(body, "session_id")) != 0) {
            session = text_of(body, "session_id");
            seq = 0;
        }
        for (const json *e = event_at(body, 0); e != NULL; e = e->next) {
            CHECK(number_of(e, "seq") > seq);
            seq = number_of(e, "seq");
        }
    }
    CHECK(mock_count(m) > 0);
    mock_free(m);
}

void run_client_tests(void)
{
    RUN(test_default_options);
    RUN(test_create_checks_its_options);
    RUN(test_null_client_is_safe);
    RUN(test_nothing_is_sent_without_consent);
    RUN(test_session_start_and_end);
    RUN(test_levels);
    RUN(test_open_levels_are_bounded);
    RUN(test_tracking_errors_queue_nothing);
    RUN(test_revoking_wipes_everything);
    RUN(test_new_session_during_a_request);
    RUN(test_401_stops_the_session);
    RUN(test_failed_batches_are_dropped);
    RUN(test_shutdown_gives_up_after_a_failure);
    RUN(test_shutdown_is_bounded);
    RUN(test_shutdown_deadline_stops_draining);
    RUN(test_full_queue_drops_the_oldest);
    RUN(test_batches_are_limited);
    RUN(test_batch_exact_64kib_boundary);
    RUN(test_flush_interval);
    RUN(test_heartbeat_when_idle);
    RUN(test_concurrent_tracking);
    RUN(test_concurrent_consent_changes);
}
