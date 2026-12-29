/* The few operating system services the client needs: a mutex, a condition
 * variable, one thread, a monotonic clock and the CSPRNG. */
#ifndef ZA_PLATFORM_H
#define ZA_PLATFORM_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#if defined(_WIN32)
#ifndef WIN32_LEAN_AND_MEAN
#define WIN32_LEAN_AND_MEAN
#endif
#include <windows.h>
typedef CRITICAL_SECTION za_mutex;
typedef CONDITION_VARIABLE za_cond;
typedef HANDLE za_thread;
#else
#include <pthread.h>
typedef pthread_mutex_t za_mutex;
typedef pthread_cond_t za_cond;
typedef pthread_t za_thread;
#endif

bool za_mutex_init(za_mutex *mutex);
void za_mutex_destroy(za_mutex *mutex);
void za_mutex_lock(za_mutex *mutex);
void za_mutex_unlock(za_mutex *mutex);

bool za_cond_init(za_cond *cond);
void za_cond_destroy(za_cond *cond);
void za_cond_signal(za_cond *cond);
/* Waits for a signal or for timeout_ms; may also wake up for no reason. */
void za_cond_wait_ms(za_cond *cond, za_mutex *mutex, uint32_t timeout_ms);

typedef void (*za_thread_fn)(void *arg);
bool za_thread_start(za_thread *thread, za_thread_fn fn, void *arg);
void za_thread_join(za_thread thread);

/* Milliseconds on a clock that never jumps. */
int64_t za_now_ms(void);

/* Fills buf from the operating system's CSPRNG; false if that fails. */
bool za_random_bytes(void *buf, size_t len);

/* Overwrites memory in a way the compiler may not remove. */
void za_wipe(void *buf, size_t len);

#endif
