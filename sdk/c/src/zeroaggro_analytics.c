/* The client: consent, session, level tracking, the bounded event queue and
 * the background thread that sends it. */
#include "zeroaggro_analytics.h"

#include "za_platform.h"
#include "za_transport.h"
#include "za_wire.h"

#include <stdlib.h>
#include <string.h>

#define DEFAULT_FLUSH_INTERVAL_MS 30000u
#define DEFAULT_HEARTBEAT_INTERVAL_MS 60000u
#define DEFAULT_TIMEOUT_MS 10000u
#define DEFAULT_QUEUE_CAPACITY 256u
#define MAX_OPEN_LEVELS 64
#define MAX_ENDPOINT_LEN 2048
/* The worker re-checks its deadlines at least this often. */
#define MAX_WAIT_MS 3600000

/* A queued event. Its strings and props follow in the same allocation. */
typedef struct queued_event {
    struct queued_event *next;
    size_t size; /* of the allocation, for wiping */
    int64_t queued_at;
    za_event event;
} queued_event;

/* A level that was started and not ended yet. */
typedef struct open_level {
    char name[ZA_MAX_PROP_STRING_LEN + 1];
    int32_t attempt;
    int64_t started_at;
} open_level;

struct za_client {
    /* Constant after za_client_create(). */
    char *endpoint;
    char auth_header[64];
    char game_version[ZA_MAX_GAME_VERSION_LEN + 1];
    za_os_family os_family;
    int64_t flush_interval;
    int64_t heartbeat_interval;
    uint32_t timeout_ms;
    uint32_t capacity;
    uint32_t send_count; /* so many queued events are sent without waiting */
    za_http_post_fn http_post;
    void *http_userdata;
    za_thread worker;

    /* Used by the worker only. */
    char *body;

    /* Everything below is guarded by `mutex`. */
    za_mutex mutex;
    za_cond wake; /* the worker is the only waiter */
    za_consent consent;

    /* The session. `active` is false before consent, after it was revoked and
     * after a 401. `generation` tells the worker whether the session it sent
     * for is still the current one. */
    bool active;
    uint32_t generation;
    char session_id[ZA_SESSION_ID_LEN + 1];
    int64_t started_at;
    int64_t last_event_at;
    int32_t last_seq;
    open_level levels[MAX_OPEN_LEVELS]; /* in order of their start */
    size_t level_count;

    queued_event *head;
    queued_event *tail;
    uint32_t queued;
    int32_t flush_upto_seq; /* events up to this seq are due now */

    bool stopping;
    int64_t stop_deadline;
};

/* ------------------------------------------------------------------ queue */

/* Copies s to *at and moves *at behind it. */
static char *copy_string(char **at, const char *s)
{
    size_t size = strlen(s) + 1;
    char *copy = *at;
    memcpy(copy, s, size);
    *at += size;
    return copy;
}

static queued_event *new_queued_event(const char *name, const za_prop *props, size_t prop_count)
{
    size_t size = sizeof(queued_event) + prop_count * sizeof(za_prop) + strlen(name) + 1;
    for (size_t i = 0; i < prop_count; i++) {
        size += strlen(props[i].key) + 1;
        if (props[i].kind == ZA_PROP_STRING) {
            size += strlen(props[i].str_val) + 1;
        }
    }
    queued_event *node = calloc(1, size);
    if (node == NULL) {
        return NULL;
    }
    za_prop *copies = (za_prop *)(node + 1); /* both are pointer-aligned */
    char *text = (char *)(copies + prop_count);
    node->size = size;
    node->event.name = copy_string(&text, name);
    node->event.props = prop_count > 0 ? copies : NULL;
    node->event.prop_count = prop_count;
    for (size_t i = 0; i < prop_count; i++) {
        copies[i] = props[i];
        copies[i].key = copy_string(&text, props[i].key);
        copies[i].str_val =
            props[i].kind == ZA_PROP_STRING ? copy_string(&text, props[i].str_val) : NULL;
    }
    return node;
}

static void drop_oldest(za_client *c)
{
    queued_event *node = c->head;
    c->head = node->next;
    if (c->head == NULL) {
        c->tail = NULL;
    }
    c->queued--;
    za_wipe(node, node->size);
    free(node);
}

static void clear_queue(za_client *c)
{
    while (c->head != NULL) {
        drop_oldest(c);
    }
}

/* Time since the session started, limited to what the contract allows. */
static int64_t session_elapsed(const za_client *c, int64_t now)
{
    int64_t elapsed = now - c->started_at;
    return elapsed < ZA_MAX_ELAPSED_MS ? elapsed : ZA_MAX_ELAPSED_MS;
}

/* Appends a validated event to the running session's queue. */
static za_error enqueue(za_client *c, const char *name, const za_prop *props, size_t prop_count,
                        int64_t now)
{
    c->last_event_at = now;
    if (c->last_seq == ZA_MAX_SEQ) {
        return ZA_OK; /* the session is out of sequence numbers */
    }
    queued_event *node = new_queued_event(name, props, prop_count);
    if (node == NULL) {
        return ZA_ERR_NO_MEMORY;
    }
    node->event.seq = ++c->last_seq;
    node->event.elapsed_ms = session_elapsed(c, now);
    node->queued_at = now;

    if (c->queued == c->capacity) {
        drop_oldest(c);
    }
    if (c->tail == NULL) {
        c->head = node;
        za_cond_signal(&c->wake); /* the worker has a new deadline */
    } else {
        c->tail->next = node;
    }
    c->tail = node;
    c->queued++;
    if (c->queued >= c->send_count) {
        za_cond_signal(&c->wake);
    }
    return ZA_OK;
}

/* ---------------------------------------------------------------- session */

static bool new_session_id(char out[ZA_SESSION_ID_LEN + 1])
{
    static const char hex[] = "0123456789abcdef";
    unsigned char raw[16];
    if (!za_random_bytes(raw, sizeof raw)) {
        return false;
    }
    raw[6] = (unsigned char)((raw[6] & 0x0f) | 0x40); /* version 4 */
    raw[8] = (unsigned char)((raw[8] & 0x3f) | 0x80); /* RFC 4122 variant */
    char *p = out;
    for (size_t i = 0; i < sizeof raw; i++) {
        if (i == 4 || i == 6 || i == 8 || i == 10) {
            *p++ = '-';
        }
        *p++ = hex[raw[i] >> 4];
        *p++ = hex[raw[i] & 0x0f];
    }
    *p = '\0';
    za_wipe(raw, sizeof raw);
    return true;
}

/* Forgets the session: its ID, open levels and queued events. */
static void wipe_session(za_client *c)
{
    clear_queue(c);
    za_wipe(c->session_id, sizeof c->session_id);
    za_wipe(c->levels, sizeof c->levels);
    c->level_count = 0;
    c->last_seq = 0;
    c->flush_upto_seq = 0;
    c->active = false;
    c->generation++;
}

/* If the CSPRNG or memory fails, no session starts and nothing is sent. */
static void start_session(za_client *c)
{
    if (!new_session_id(c->session_id)) {
        return;
    }
    c->started_at = za_now_ms();
    c->active = true;
    if (enqueue(c, "session.start", NULL, 0, c->started_at) != ZA_OK) {
        wipe_session(c);
    }
}

/* ----------------------------------------------------------------- worker */

/* Moves the due events that fit one batch into c->body; returns its length. */
static size_t take_batch(za_client *c)
{
    za_writer w = {c->body, ZA_MAX_BATCH_BYTES, 0};
    za_write_batch_head(&w, c->session_id, c->game_version, c->os_family);
    for (int n = 0; c->head != NULL && n < ZA_MAX_EVENTS_PER_BATCH; n++) {
        size_t before = w.len;
        if (n > 0) {
            za_write_batch_separator(&w);
        }
        za_write_event(&w, &c->head->event);
        if (w.len + ZA_BATCH_TAIL_LEN > ZA_MAX_BATCH_BYTES) {
            w.len = before; /* leave it for the next batch; one always fits */
            break;
        }
        drop_oldest(c);
    }
    za_write_batch_tail(&w);
    c->body[w.len] = '\0';
    return w.len;
}

/* Whether the oldest event has waited for the whole flush interval. */
static bool head_expired(const za_client *c, int64_t now)
{
    return c->head != NULL && now - c->head->queued_at >= c->flush_interval;
}

static bool batch_is_due(const za_client *c, int64_t now)
{
    return c->head != NULL && (c->stopping || c->queued >= c->send_count || head_expired(c, now) ||
                               c->head->event.seq <= c->flush_upto_seq);
}

/* Sends one batch. Called with the mutex held, which is released while the
 * request runs. */
static void send_batch(za_client *c, int64_t now)
{
    uint32_t generation = c->generation;
    if (head_expired(c, now)) {
        c->flush_upto_seq = c->last_seq; /* send everything queued, not just one batch */
    }
    size_t len = take_batch(c);
    uint32_t timeout = c->timeout_ms;
    if (c->stopping && c->stop_deadline - now < timeout) {
        timeout = (uint32_t)(c->stop_deadline - now);
    }
    za_mutex_unlock(&c->mutex);

    int status = c->http_post(c->endpoint, c->auth_header, c->body, len, timeout,
                              c->http_userdata);
    za_wipe(c->body, len);

    za_mutex_lock(&c->mutex);
    if (generation != c->generation) {
        return; /* consent changed meanwhile: the answer is about an old session */
    }
    bool ok = status >= 200 && status < 300;
    if (status == 401) {
        wipe_session(c); /* bad or disabled key: silent until consent is given anew */
    } else if (!ok && c->stopping) {
        clear_queue(c); /* do not hold up the shutdown with more attempts */
    }
    /* Any other failure loses just this batch: analytics never retries. */
}

static void worker_main(void *arg)
{
    za_client *c = arg;
    za_mutex_lock(&c->mutex);
    for (;;) {
        int64_t now = za_now_ms();
        if (c->stopping && now >= c->stop_deadline) {
            clear_queue(c);
        }
        if (c->active && !c->stopping && now - c->last_event_at >= c->heartbeat_interval) {
            (void)enqueue(c, "session.heartbeat", NULL, 0, now);
        }
        if (batch_is_due(c, now)) {
            send_batch(c, now);
            continue;
        }
        if (c->stopping) {
            break;
        }
        int64_t wait = MAX_WAIT_MS;
        if (c->active && c->last_event_at + c->heartbeat_interval - now < wait) {
            wait = c->last_event_at + c->heartbeat_interval - now;
        }
        if (c->head != NULL && c->head->queued_at + c->flush_interval - now < wait) {
            wait = c->head->queued_at + c->flush_interval - now;
        }
        za_cond_wait_ms(&c->wake, &c->mutex, (uint32_t)wait);
    }
    za_mutex_unlock(&c->mutex);
}

/* -------------------------------------------------------------- lifecycle */

za_options za_options_default(const char *public_key, const char *game_version)
{
    za_options opts;
    memset(&opts, 0, sizeof opts);
    opts.public_key = public_key;
    opts.game_version = game_version;
    opts.endpoint = ZA_DEFAULT_ENDPOINT;
    opts.os_family = ZA_OS_AUTO;
    opts.flush_interval_ms = DEFAULT_FLUSH_INTERVAL_MS;
    opts.heartbeat_interval_ms = DEFAULT_HEARTBEAT_INTERVAL_MS;
    opts.timeout_ms = DEFAULT_TIMEOUT_MS;
    opts.max_queue_capacity = DEFAULT_QUEUE_CAPACITY;
    return opts;
}

/* An http(s) URL with a host, printable ASCII only, so that a transport can
 * put it into a request without further checks. */
static bool valid_endpoint(const char *url)
{
    size_t scheme;
    if (strncmp(url, "https://", 8) == 0) {
        scheme = 8;
    } else if (strncmp(url, "http://", 7) == 0) {
        scheme = 7;
    } else {
        return false;
    }
    if (url[scheme] == '\0' || url[scheme] == '/') {
        return false;
    }
    size_t len = scheme;
    for (; url[len] != '\0'; len++) {
        if (url[len] <= ' ' || url[len] > '~' || len == MAX_ENDPOINT_LEN) {
            return false;
        }
    }
    return true;
}

static uint32_t or_default(uint32_t value, uint32_t fallback)
{
    return value != 0 ? value : fallback;
}

/* Frees a client without a running worker. */
static void free_client(za_client *c)
{
    free(c->body);
    free(c->endpoint);
    za_wipe(c, sizeof *c);
    free(c);
}

za_client *za_client_create(const za_options *opts)
{
    if (opts == NULL || za_validate_public_key(opts->public_key) != ZA_OK) {
        return NULL;
    }
    const char *game_version = opts->game_version != NULL ? opts->game_version : "";
    const char *endpoint = opts->endpoint != NULL ? opts->endpoint : ZA_DEFAULT_ENDPOINT;
    za_os_family os_family = za_resolve_os(opts->os_family);
    za_http_post_fn http_post = opts->http_post != NULL ? opts->http_post : za_builtin_transport();
    if (za_validate_game_version(game_version) != ZA_OK || !valid_endpoint(endpoint) ||
        za_os_name(os_family) == NULL || http_post == NULL) {
        return NULL;
    }

    za_client *c = calloc(1, sizeof *c);
    if (c == NULL) {
        return NULL;
    }
    size_t endpoint_size = strlen(endpoint) + 1;
    c->endpoint = malloc(endpoint_size);
    c->body = malloc(ZA_MAX_BATCH_BYTES + 1);
    if (c->endpoint == NULL || c->body == NULL) {
        free_client(c);
        return NULL;
    }
    memcpy(c->endpoint, endpoint, endpoint_size);
    memcpy(c->auth_header, "Bearer ", 7);
    memcpy(c->auth_header + 7, opts->public_key, strlen(opts->public_key) + 1);
    memcpy(c->game_version, game_version, strlen(game_version) + 1);
    c->os_family = os_family;
    c->flush_interval = or_default(opts->flush_interval_ms, DEFAULT_FLUSH_INTERVAL_MS);
    c->heartbeat_interval = or_default(opts->heartbeat_interval_ms, DEFAULT_HEARTBEAT_INTERVAL_MS);
    c->timeout_ms = or_default(opts->timeout_ms, DEFAULT_TIMEOUT_MS);
    c->capacity = or_default(opts->max_queue_capacity, DEFAULT_QUEUE_CAPACITY);
    c->send_count = c->capacity < ZA_MAX_EVENTS_PER_BATCH ? c->capacity : ZA_MAX_EVENTS_PER_BATCH;
    c->http_post = http_post;
    c->http_userdata = opts->http_userdata;
    c->consent = ZA_CONSENT_UNDECIDED;

    if (!za_mutex_init(&c->mutex)) {
        free_client(c);
        return NULL;
    }
    if (!za_cond_init(&c->wake)) {
        za_mutex_destroy(&c->mutex);
        free_client(c);
        return NULL;
    }
    if (!za_thread_start(&c->worker, worker_main, c)) {
        za_cond_destroy(&c->wake);
        za_mutex_destroy(&c->mutex);
        free_client(c);
        return NULL;
    }
    return c;
}

void za_client_destroy(za_client *client)
{
    if (client == NULL) {
        return;
    }
    za_client *c = client;
    za_mutex_lock(&c->mutex);
    int64_t now = za_now_ms();
    if (c->active) {
        za_prop duration = za_prop_num("duration_ms", (double)session_elapsed(c, now));
        (void)enqueue(c, "session.end", &duration, 1, now);
    }
    c->stopping = true;
    c->stop_deadline = now + c->timeout_ms;
    za_cond_signal(&c->wake);
    za_mutex_unlock(&c->mutex);

    za_thread_join(c->worker);
    wipe_session(c);
    za_cond_destroy(&c->wake);
    za_mutex_destroy(&c->mutex);
    free_client(c);
}

za_consent za_client_get_consent(const za_client *client)
{
    if (client == NULL) {
        return ZA_CONSENT_UNDECIDED;
    }
    za_client *c = (za_client *)client; /* only to lock the mutex */
    za_mutex_lock(&c->mutex);
    za_consent consent = c->consent;
    za_mutex_unlock(&c->mutex);
    return consent;
}

void za_client_set_consent(za_client *client, za_consent consent)
{
    if (client == NULL) {
        return;
    }
    if (consent != ZA_CONSENT_ACCEPTED && consent != ZA_CONSENT_UNDECIDED) {
        consent = ZA_CONSENT_DECLINED;
    }
    za_mutex_lock(&client->mutex);
    if (consent != client->consent) {
        client->consent = consent;
        wipe_session(client);
        if (consent == ZA_CONSENT_ACCEPTED) {
            start_session(client);
        }
    }
    za_mutex_unlock(&client->mutex);
}

void za_client_flush(za_client *client)
{
    if (client == NULL) {
        return;
    }
    za_mutex_lock(&client->mutex);
    client->flush_upto_seq = client->last_seq;
    za_cond_signal(&client->wake);
    za_mutex_unlock(&client->mutex);
}

/* --------------------------------------------------------------- tracking */

/* Checks an event as it will be queued. */
static za_error check_event(const char *name, const za_prop *props, size_t prop_count)
{
    za_event event = {1, name, 0, props, prop_count};
    return za_validate_event(&event);
}

/* Joins the automatic props of a level event, already in all[0..count), and
 * the caller's extra ones, and checks the result. */
static za_error add_props(const char *name, za_prop all[ZA_MAX_PROPS_PER_EVENT], size_t count,
                          const za_prop *extra, size_t extra_count)
{
    if (extra_count > ZA_MAX_PROPS_PER_EVENT - count) {
        return ZA_ERR_TOO_MANY_PROPS;
    }
    if (extra_count > 0) {
        if (extra == NULL) {
            return ZA_ERR_INVALID_ARG;
        }
        memcpy(all + count, extra, extra_count * sizeof *extra);
    }
    return check_event(name, all, count + extra_count);
}

static void forget_level(za_client *c, size_t index)
{
    c->level_count--;
    memmove(&c->levels[index], &c->levels[index + 1],
            (c->level_count - index) * sizeof c->levels[0]);
}

/* Returns the index of an open level, or c->level_count. */
static size_t find_level(const za_client *c, const char *name)
{
    size_t i = 0;
    while (i < c->level_count && strcmp(c->levels[i].name, name) != 0) {
        i++;
    }
    return i;
}

za_error za_client_level_start(za_client *client, const char *level, int32_t attempt,
                               const za_prop *props, size_t prop_count)
{
    if (client == NULL || level == NULL) {
        return ZA_ERR_INVALID_ARG;
    }
    if (attempt < 1) {
        attempt = 1;
    }
    za_prop all[ZA_MAX_PROPS_PER_EVENT];
    all[0] = za_prop_str("level", level);
    all[1] = za_prop_num("attempt", attempt);
    za_error err = add_props("level.start", all, 2, props, prop_count);
    if (err != ZA_OK) {
        return err;
    }

    za_mutex_lock(&client->mutex);
    if (client->active) {
        int64_t now = za_now_ms();
        err = enqueue(client, "level.start", all, 2 + prop_count, now);
        if (err == ZA_OK) {
            size_t i = find_level(client, level);
            if (i < client->level_count) {
                forget_level(client, i);
            } else if (client->level_count == MAX_OPEN_LEVELS) {
                forget_level(client, 0);
            }
            open_level *open = &client->levels[client->level_count++];
            memcpy(open->name, level, strlen(level) + 1);
            open->attempt = attempt;
            open->started_at = now;
        }
    }
    za_mutex_unlock(&client->mutex);
    return err;
}

za_error za_client_level_end(za_client *client, const char *level, za_outcome outcome,
                             int64_t duration_ms, int32_t attempt, const za_prop *props,
                             size_t prop_count)
{
    static const char *const outcomes[] = {"pass", "fail", "abandon"};
    if (client == NULL || level == NULL || (unsigned)outcome > ZA_OUTCOME_ABANDON) {
        return ZA_ERR_INVALID_ARG;
    }
    /* Check with all four automatic props, so that the result of a call does
     * not depend on whether the level was started. */
    za_prop all[ZA_MAX_PROPS_PER_EVENT];
    all[0] = za_prop_str("level", level);
    all[1] = za_prop_str("outcome", outcomes[outcome]);
    all[2] = za_prop_num("duration_ms", (double)duration_ms);
    all[3] = za_prop_num("attempt", attempt);
    za_error err = add_props("level.end", all, 4, props, prop_count);
    if (err != ZA_OK) {
        return err;
    }

    za_mutex_lock(&client->mutex);
    if (client->active) {
        int64_t now = za_now_ms();
        size_t i = find_level(client, level);
        bool started = i < client->level_count;
        size_t count = 4 + prop_count;
        if (started && duration_ms < 0) {
            all[2].num_val = (double)(now - client->levels[i].started_at);
        }
        if (started && attempt < 1) {
            all[3].num_val = client->levels[i].attempt;
        }
        /* Leave out what is unknown; the order of props does not matter. */
        if (!started && attempt < 1) {
            all[3] = all[--count];
        }
        if (!started && duration_ms < 0) {
            all[2] = all[--count];
        }
        err = enqueue(client, "level.end", all, count, now);
        if (err == ZA_OK && started) {
            forget_level(client, i);
        }
    }
    za_mutex_unlock(&client->mutex);
    return err;
}

za_error za_client_track(za_client *client, const char *event_name, const za_prop *props,
                         size_t prop_count)
{
    if (client == NULL) {
        return ZA_ERR_INVALID_ARG;
    }
    za_error err = check_event(event_name, props, prop_count);
    if (err != ZA_OK) {
        return err;
    }
    za_mutex_lock(&client->mutex);
    if (client->active) {
        err = enqueue(client, event_name, props, prop_count, za_now_ms());
    }
    za_mutex_unlock(&client->mutex);
    return err;
}
