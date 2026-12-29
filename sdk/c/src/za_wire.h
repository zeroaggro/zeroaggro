/* Wire contract version 1: validation and canonical JSON encoding.
 *
 * The normative description is the package documentation of
 * public/pkg/analytics; its testdata/ fixtures pin this implementation. */
#ifndef ZA_WIRE_H
#define ZA_WIRE_H

#include "zeroaggro_analytics.h"

#define ZA_SESSION_ID_LEN 36
#define ZA_MAX_SEQ INT32_MAX

/* A bounded output buffer. `len` keeps counting past `cap`, so one pass both
 * writes and measures. */
typedef struct za_writer {
    char *buf;
    size_t cap;
    size_t len;
} za_writer;

/* Replaces ZA_OS_AUTO by the platform this library was compiled for. */
za_os_family za_resolve_os(za_os_family family);

/* The wire name of a resolved family, or NULL for an unknown value. */
const char *za_os_name(za_os_family family);

/* Checks the name, elapsed_ms and props of an event (not its seq). */
za_error za_validate_event(const za_event *event);

/* A batch is written as head, events with a separator between them, tail. The
 * writers expect validated input. */
void za_write_batch_head(za_writer *w, const char *session_id, const char *game_version,
                         za_os_family family);
void za_write_event(za_writer *w, const za_event *event);
void za_write_batch_separator(za_writer *w);
void za_write_batch_tail(za_writer *w);
#define ZA_BATCH_TAIL_LEN 2

#endif
