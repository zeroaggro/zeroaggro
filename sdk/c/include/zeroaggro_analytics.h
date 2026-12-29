/**
 * @file zeroaggro_analytics.h
 * @brief ZeroAggro Analytics: anonymous, opt-in game and app analytics (C11).
 *
 * The library sends small batches of anonymous events to the ZeroAggro
 * analytics ingest endpoint (wire contract version 1). It has no third-party
 * dependencies, never blocks the calling thread on the network and never
 * stores anything on disk.
 *
 * Privacy contract:
 *  - A new client is ::ZA_CONSENT_UNDECIDED. Until the player accepts, it
 *    creates no session ID, keeps no events and makes no network request.
 *  - The session ID is a random UUID version 4 from the operating system's
 *    CSPRNG. It lives in memory only and is never derived from the user, the
 *    device or the install.
 *  - Revoking consent wipes the session ID, the open levels and every queued
 *    event at once.
 *  - Do not put personal data or identifiers into event names, props, level
 *    names or the game version.
 *
 * Quick start:
 * @code
 * za_options opts = za_options_default("za_pub_...", "1.0.0");
 * za_client *analytics = za_client_create(&opts);
 *
 * // Once the player has agreed:
 * za_client_set_consent(analytics, ZA_CONSENT_ACCEPTED);
 *
 * za_client_level_start(analytics, "1-1", 1, NULL, 0);
 * za_client_level_end(analytics, "1-1", ZA_OUTCOME_PASS, -1, 0, NULL, 0);
 *
 * za_prop props[] = { za_prop_str("item", "sword"), za_prop_num("count", 1) };
 * za_client_track(analytics, "shop.purchase", props, 2);
 *
 * za_client_destroy(analytics); // sends session.end
 * @endcode
 *
 * Thread safety: every function may be called from any thread, except that
 * za_client_destroy() must be the last call on its client.
 *
 * Strings: all strings are NUL-terminated UTF-8. The library copies what it
 * keeps, so arguments only have to live until the call returns. Every length
 * limit counts UTF-8 bytes, not characters.
 */
#ifndef ZEROAGGRO_ANALYTICS_H
#define ZEROAGGRO_ANALYTICS_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

/**
 * @def ZA_API
 * @brief Marks a public function.
 *
 * On Windows, define `ZA_STATIC` when you link the static library; without it
 * the functions are imported from `zeroaggro_analytics.dll`.
 * `ZA_BUILDING_DLL` is defined only while the shared library itself is built.
 */
#if defined(_WIN32)
#  if defined(ZA_STATIC)
#    define ZA_API
#  elif defined(ZA_BUILDING_DLL)
#    define ZA_API __declspec(dllexport)
#  else
#    define ZA_API __declspec(dllimport)
#  endif
#elif defined(ZA_BUILDING_DLL) && (defined(__GNUC__) || defined(__clang__))
#  define ZA_API __attribute__((visibility("default")))
#else
#  define ZA_API
#endif

/** @brief Default ingest endpoint, used by za_options_default(). */
#define ZA_DEFAULT_ENDPOINT "https://in.zeroaggro.com/api/v1/analytics/ingest"

/** @name Wire limits (contract version 1)
 *  Lengths are in UTF-8 bytes, without the terminating NUL.
 *  @{ */
/** @brief Maximum size of one encoded batch (64 KiB). */
#define ZA_MAX_BATCH_BYTES 65536
/** @brief Maximum number of events in one batch (the minimum is 1). */
#define ZA_MAX_EVENTS_PER_BATCH 50
/** @brief Maximum number of props on one event. */
#define ZA_MAX_PROPS_PER_EVENT 16
/** @brief Maximum length of an event name. */
#define ZA_MAX_EVENT_NAME_LEN 64
/** @brief Maximum length of a prop key. */
#define ZA_MAX_PROP_KEY_LEN 32
/** @brief Maximum length of a string prop value, and so of a level name. */
#define ZA_MAX_PROP_STRING_LEN 64
/** @brief Maximum length of the game version. */
#define ZA_MAX_GAME_VERSION_LEN 32
/** @brief Maximum `elapsed_ms` of an event (7 days in milliseconds). */
#define ZA_MAX_ELAPSED_MS 604800000
/** @} */

#ifdef __cplusplus
extern "C" {
#endif

/* ------------------------------------------------------------------ types */

/** @brief An analytics client. Create it with za_client_create(). */
typedef struct za_client za_client;

/** @brief The player's decision about analytics. */
typedef enum za_consent {
    ZA_CONSENT_UNDECIDED = 0, /**< Not asked yet: nothing is recorded or sent. */
    ZA_CONSENT_ACCEPTED = 1,  /**< Agreed: a session runs and events are sent. */
    ZA_CONSENT_DECLINED = 2   /**< Refused or revoked: nothing is recorded or sent. */
} za_consent;

/** @brief How one attempt at a level ended. */
typedef enum za_outcome {
    ZA_OUTCOME_PASS = 0,   /**< The level was completed (`"pass"`). */
    ZA_OUTCOME_FAIL = 1,   /**< The level was lost (`"fail"`). */
    ZA_OUTCOME_ABANDON = 2 /**< The player left the level (`"abandon"`). */
} za_outcome;

/** @brief Coarse operating system family sent with every batch. */
typedef enum za_os_family {
    ZA_OS_AUTO = 0, /**< The platform the library was compiled for. */
    ZA_OS_WINDOWS,  /**< `"windows"` */
    ZA_OS_LINUX,    /**< `"linux"` */
    ZA_OS_MACOS,    /**< `"macos"` */
    ZA_OS_ANDROID,  /**< `"android"` */
    ZA_OS_IOS,      /**< `"ios"` */
    ZA_OS_WEB,      /**< `"web"` */
    ZA_OS_OTHER     /**< `"other"` */
} za_os_family;

/** @brief The type of a prop value; selects the field of ::za_prop in use. */
typedef enum za_prop_kind {
    ZA_PROP_STRING = 0, /**< Uses za_prop::str_val. */
    ZA_PROP_NUMBER = 1, /**< Uses za_prop::num_val. */
    ZA_PROP_BOOL = 2    /**< Uses za_prop::bool_val. */
} za_prop_kind;

/** @brief Result of a call. Everything except ::ZA_OK means "not recorded". */
typedef enum za_error {
    ZA_OK = 0,             /**< Success. */
    ZA_ERR_INVALID_ARG,    /**< NULL where a value is required, or an unknown enum value. */
    ZA_ERR_INVALID_FORMAT, /**< A string breaks its pattern or character set, or a prop key repeats. */
    ZA_ERR_TOO_LONG,       /**< A string is over its limit in UTF-8 bytes. */
    ZA_ERR_TOO_MANY_PROPS, /**< More than ::ZA_MAX_PROPS_PER_EVENT props, automatic ones included. */
    ZA_ERR_OUT_OF_RANGE,   /**< A number, or the number of events, is outside its range, or `seq` does not increase. */
    ZA_ERR_NOT_FINITE,     /**< A number prop is NaN or infinite. */
    ZA_ERR_TOO_LARGE,      /**< The encoded batch is over ::ZA_MAX_BATCH_BYTES or does not fit the buffer. */
    ZA_ERR_NO_MEMORY       /**< Out of memory. */
} za_error;

/**
 * @brief One key/value pair attached to an event.
 *
 * Build props with za_prop_str(), za_prop_num() and za_prop_bool(). Keys match
 * `^[a-z0-9][a-z0-9_.-]{0,31}$` and must be unique within one event.
 */
typedef struct za_prop {
    const char *key;     /**< The key. */
    za_prop_kind kind;   /**< Which of the values below is used. */
    const char *str_val; /**< String value, see za_validate_prop_string(). */
    double num_val;      /**< Finite number value. */
    bool bool_val;       /**< Boolean value. */
} za_prop;

/**
 * @brief Returns a string prop. Neither string is copied until the prop is
 * passed to a tracking call.
 * @param key The prop key.
 * @param val At most ::ZA_MAX_PROP_STRING_LEN bytes of UTF-8.
 */
static inline za_prop za_prop_str(const char *key, const char *val)
{
    za_prop p;
    p.key = key;
    p.kind = ZA_PROP_STRING;
    p.str_val = val;
    p.num_val = 0.0;
    p.bool_val = false;
    return p;
}

/**
 * @brief Returns a number prop.
 *
 * Numbers are IEEE 754 doubles: integers are exact up to 2^53. Send larger
 * ones that must stay exact as strings.
 * @param key The prop key.
 * @param val A finite number.
 */
static inline za_prop za_prop_num(const char *key, double val)
{
    za_prop p;
    p.key = key;
    p.kind = ZA_PROP_NUMBER;
    p.str_val = NULL;
    p.num_val = val;
    p.bool_val = false;
    return p;
}

/**
 * @brief Returns a boolean prop.
 * @param key The prop key.
 * @param val The value.
 */
static inline za_prop za_prop_bool(const char *key, bool val)
{
    za_prop p;
    p.key = key;
    p.kind = ZA_PROP_BOOL;
    p.str_val = NULL;
    p.num_val = 0.0;
    p.bool_val = val;
    return p;
}

/**
 * @brief Custom HTTP transport: sends one batch with a POST request.
 *
 * The callback runs on the client's background thread, one call at a time,
 * and may block. It should give up after @p timeout_ms, because
 * za_client_destroy() waits for it. It must not call za_client_destroy(). All
 * pointers are valid only during the call.
 *
 * Send exactly two headers of your own, `Authorization: <auth_header>` and
 * `Content-Type: application/json`, and neither cookies nor device details. Do
 * not follow redirects and do not retry.
 *
 * @param url         The endpoint from za_options::endpoint.
 * @param auth_header The value of the `Authorization` header:
 *                    `Bearer za_pub_...`.
 * @param body        The JSON body (also NUL-terminated).
 * @param body_len    Length of @p body in bytes, without the NUL.
 * @param timeout_ms  Time allowed for the whole request.
 * @param userdata    za_options::http_userdata.
 * @return The HTTP status code (e.g. 204, 401, 429, 503), or a value <= 0 when
 *         there was no response.
 */
typedef int (*za_http_post_fn)(const char *url, const char *auth_header,
                               const char *body, size_t body_len,
                               uint32_t timeout_ms, void *userdata);

/**
 * @brief Client configuration. Start from za_options_default() and change what
 * you need. In every numeric field and in `endpoint`, 0 or NULL selects the
 * default.
 */
typedef struct za_options {
    const char *public_key;         /**< Public ingest key, `za_pub_` + 32 lowercase hex digits. */
    const char *game_version;       /**< Game version, see za_validate_game_version(); NULL is "". */
    const char *endpoint;           /**< Ingest URL, `https://` or `http://`. */
    za_os_family os_family;         /**< OS family to report; default ::ZA_OS_AUTO. */
    uint32_t flush_interval_ms;     /**< Longest time an event waits before it is sent; default 30000. 50 queued events, or a full queue, are sent at once. */
    uint32_t heartbeat_interval_ms; /**< Quiet time after which `session.heartbeat` is recorded; default 60000. */
    uint32_t timeout_ms;            /**< Limit for one request, and for za_client_destroy(); default 10000. */
    uint32_t max_queue_capacity;    /**< Most events held in memory; the oldest is dropped when full; default 256. */
    za_http_post_fn http_post;      /**< Custom transport; NULL selects the built-in one. */
    void *http_userdata;            /**< Passed to @ref http_post unchanged. */
} za_options;

/* ----------------------------------------------------------------- client */

/**
 * @brief Returns the default options: ::ZA_DEFAULT_ENDPOINT, ::ZA_OS_AUTO, a
 * flush every 30 s, a heartbeat every 60 s, a 10 s timeout, 256 queued events
 * and the built-in transport.
 *
 * The strings are not copied; keep them alive until za_client_create() returns.
 * @param public_key   Public ingest key of the analytics app.
 * @param game_version Version of the game, or NULL.
 */
ZA_API za_options za_options_default(const char *public_key, const char *game_version);

/**
 * @brief Creates a client in the state ::ZA_CONSENT_UNDECIDED.
 *
 * Nothing is recorded or sent before za_client_set_consent() is called with
 * ::ZA_CONSENT_ACCEPTED.
 *
 * @param opts The options; copied, including the strings.
 * @return The client, or NULL if an option is invalid (key, game version,
 *         endpoint, OS family), if no transport exists (a build without
 *         WinHTTP or libcurl and no za_options::http_post) or if memory or a
 *         thread is not available. Every function accepts a NULL client and
 *         does nothing, so a game can keep running without analytics.
 */
ZA_API za_client *za_client_create(const za_options *opts);

/**
 * @brief Ends the session and frees the client.
 *
 * If a session is running, records `session.end` with its duration and sends
 * what is queued. Blocks for at most about za_options::timeout_ms, then
 * discards the rest. The client must not be used during or after this call.
 * Do not call it from `DllMain` or from the transport callback.
 *
 * @param client The client, or NULL.
 */
ZA_API void za_client_destroy(za_client *client);

/**
 * @brief Returns the current consent state.
 * @param client The client; NULL gives ::ZA_CONSENT_UNDECIDED.
 */
ZA_API za_consent za_client_get_consent(const za_client *client);

/**
 * @brief Records the player's decision.
 *
 * The library does not store the decision: save it with the game's settings
 * and pass it again on the next launch.
 *
 *  - ::ZA_CONSENT_ACCEPTED starts a session with a new random ID and records
 *    `session.start`. If consent was already given, nothing changes.
 *  - ::ZA_CONSENT_DECLINED and ::ZA_CONSENT_UNDECIDED wipe the session ID, the
 *    open levels and all queued events before the call returns, without
 *    sending `session.end`. A request that is already on its way cannot be
 *    recalled.
 *
 * @param client  The client; NULL is ignored.
 * @param consent The decision; unknown values count as ::ZA_CONSENT_DECLINED.
 */
ZA_API void za_client_set_consent(za_client *client, za_consent consent);

/**
 * @brief Records `level.start` and remembers the start time and attempt for
 * the matching za_client_level_end().
 *
 * Adds the props `level` and `attempt`, which leaves room for 14 more. Starting
 * a level again replaces its previous start. At most 64 levels can be open at
 * once; beyond that the one started first is forgotten.
 *
 * Like all tracking calls it only queues the event. The arguments are always
 * checked, but without consent a valid call does nothing and returns ::ZA_OK.
 *
 * @param client     The client.
 * @param level      Level name; follows the rules of za_validate_prop_string().
 * @param attempt    1 for the first attempt in this session, then 2, 3, ...;
 *                   0 or less counts as 1.
 * @param props      Additional props, or NULL.
 * @param prop_count Number of entries in @p props.
 */
ZA_API za_error za_client_level_start(za_client *client, const char *level, int32_t attempt,
                                      const za_prop *props, size_t prop_count);

/**
 * @brief Records `level.end`.
 *
 * Adds the props `level`, `outcome`, `duration_ms` and `attempt`, which leaves
 * room for 12 more. Without a matching za_client_level_start(), a duration or
 * attempt that was not passed is left out of the event.
 *
 * @param client      The client.
 * @param level       Level name, as passed to za_client_level_start().
 * @param outcome     How the attempt ended.
 * @param duration_ms Duration in milliseconds, or a negative value to use the
 *                    time since the matching za_client_level_start().
 * @param attempt     The attempt, or 0 or less to use the one passed to the
 *                    matching za_client_level_start().
 * @param props       Additional props, or NULL.
 * @param prop_count  Number of entries in @p props.
 */
ZA_API za_error za_client_level_end(za_client *client, const char *level, za_outcome outcome,
                                    int64_t duration_ms, int32_t attempt,
                                    const za_prop *props, size_t prop_count);

/**
 * @brief Records a custom event.
 *
 * Do not use the names `session.start`, `session.heartbeat`, `session.end`,
 * `level.start` and `level.end`: the library sends those itself.
 *
 * @param client     The client.
 * @param event_name Event name, see za_validate_event_name().
 * @param props      Up to ::ZA_MAX_PROPS_PER_EVENT props, or NULL.
 * @param prop_count Number of entries in @p props.
 */
ZA_API za_error za_client_track(za_client *client, const char *event_name,
                                const za_prop *props, size_t prop_count);

/**
 * @brief Asks the background thread to send everything queued so far now.
 *
 * Returns immediately, so it is safe on the game thread; it does not wait for
 * the result. Useful before the app goes to the background.
 * @param client The client; NULL is ignored.
 */
ZA_API void za_client_flush(za_client *client);

/* ------------------------------------------------- validation and encoding */

/**
 * @name Validators
 * Check one value against the wire contract. Each returns ::ZA_OK,
 * ::ZA_ERR_INVALID_ARG for NULL, ::ZA_ERR_TOO_LONG or ::ZA_ERR_INVALID_FORMAT.
 * @{ */
/** @brief Checks a public ingest key: `^za_pub_[0-9a-f]{32}$` (format only). */
ZA_API za_error za_validate_public_key(const char *public_key);
/** @brief Checks an event name: `^[a-z0-9][a-z0-9._-]{0,63}$`. */
ZA_API za_error za_validate_event_name(const char *event_name);
/** @brief Checks a prop key: `^[a-z0-9][a-z0-9_.-]{0,31}$`. */
ZA_API za_error za_validate_prop_key(const char *key);
/** @brief Checks a game version: 0..32 bytes of printable ASCII (0x20..0x7E)
 *  without a leading or trailing space. */
ZA_API za_error za_validate_game_version(const char *game_version);
/** @brief Checks a string prop value: at most 64 bytes of valid UTF-8 without
 *  control characters (U+0000..U+001F, U+007F..U+009F) and without U+FFFD. */
ZA_API za_error za_validate_prop_string(const char *value);
/** @} */

/** @brief One event of a ::za_batch. */
typedef struct za_event {
    int32_t seq;          /**< 1..2147483647, strictly increasing within a batch; gaps are fine. */
    const char *name;     /**< Event name, see za_validate_event_name(). */
    int64_t elapsed_ms;   /**< Time since the session started, 0..::ZA_MAX_ELAPSED_MS. */
    const za_prop *props; /**< The props in any order, or NULL. */
    size_t prop_count;    /**< Number of entries in @ref props. */
} za_event;

/**
 * @brief One request body.
 *
 * Only needed to encode batches yourself with za_encode_batch(); ::za_client
 * does this internally.
 */
typedef struct za_batch {
    const char *session_id;   /**< Random UUID version 4 in lowercase canonical form. */
    const char *game_version; /**< Game version; NULL is "". */
    za_os_family os_family;   /**< OS family; ::ZA_OS_AUTO is resolved to a platform. */
    const za_event *events;   /**< The events. */
    size_t event_count;       /**< 1..::ZA_MAX_EVENTS_PER_BATCH. */
} za_batch;

/**
 * @brief Validates a batch and writes its canonical JSON encoding.
 *
 * The output is byte-for-byte the canonical form of the wire contract: compact,
 * fixed key order, prop keys in byte order, ECMAScript number formatting, and
 * only `"` and `\` escaped. It does not depend on the locale.
 *
 * A buffer of ::ZA_MAX_BATCH_BYTES + 1 bytes always suffices. To measure first,
 * pass NULL and 0: the call returns ::ZA_OK and sets @p out_len.
 *
 * @param batch    The batch.
 * @param buf      Output buffer, or NULL to measure.
 * @param buf_size Size of @p buf in bytes.
 * @param out_len  Receives the length of the encoding without the NUL; may be
 *                 NULL. It is 0 on error, except that ::ZA_ERR_TOO_LARGE sets
 *                 it to the length that would have been needed.
 * @return ::ZA_OK, or the first violation found. The output is NUL-terminated,
 *         and @p buf must have room for that.
 */
ZA_API za_error za_encode_batch(const za_batch *batch, char *buf, size_t buf_size, size_t *out_len);

#ifdef __cplusplus
} /* extern "C" */
#endif

#endif /* ZEROAGGRO_ANALYTICS_H */
