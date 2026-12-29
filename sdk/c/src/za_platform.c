/* Declare the POSIX and system functions that -std=c11 hides. */
#if defined(__APPLE__)
#define _DARWIN_C_SOURCE 1
#elif !defined(_WIN32) && !defined(_GNU_SOURCE)
#define _GNU_SOURCE 1
#endif

#include "za_platform.h"

#include <stdlib.h>

void za_wipe(void *buf, size_t len)
{
    volatile unsigned char *p = buf;
    while (len-- > 0) {
        *p++ = 0;
    }
}

/* The entry point and argument, handed over to the new thread. */
typedef struct thread_start {
    za_thread_fn fn;
    void *arg;
} thread_start;

static void run_thread(void *start)
{
    thread_start s = *(thread_start *)start;
    free(start);
    s.fn(s.arg);
}

#if defined(_WIN32)

#include <bcrypt.h>
#include <process.h>

bool za_mutex_init(za_mutex *mutex)
{
    InitializeCriticalSection(mutex);
    return true;
}

void za_mutex_destroy(za_mutex *mutex) { DeleteCriticalSection(mutex); }
void za_mutex_lock(za_mutex *mutex) { EnterCriticalSection(mutex); }
void za_mutex_unlock(za_mutex *mutex) { LeaveCriticalSection(mutex); }

bool za_cond_init(za_cond *cond)
{
    InitializeConditionVariable(cond);
    return true;
}

void za_cond_destroy(za_cond *cond) { (void)cond; }
void za_cond_signal(za_cond *cond) { WakeConditionVariable(cond); }

void za_cond_wait_ms(za_cond *cond, za_mutex *mutex, uint32_t timeout_ms)
{
    SleepConditionVariableCS(cond, mutex, timeout_ms);
}

static unsigned __stdcall thread_main(void *start)
{
    run_thread(start);
    return 0;
}

bool za_thread_start(za_thread *thread, za_thread_fn fn, void *arg)
{
    thread_start *start = malloc(sizeof *start);
    if (start == NULL) {
        return false;
    }
    start->fn = fn;
    start->arg = arg;
    uintptr_t handle = _beginthreadex(NULL, 0, thread_main, start, 0, NULL);
    if (handle == 0) {
        free(start);
        return false;
    }
    *thread = (HANDLE)handle;
    return true;
}

void za_thread_join(za_thread thread)
{
    WaitForSingleObject(thread, INFINITE);
    CloseHandle(thread);
}

int64_t za_now_ms(void)
{
    LARGE_INTEGER frequency, now;
    QueryPerformanceFrequency(&frequency);
    QueryPerformanceCounter(&now);
    /* Split, so that the multiplication cannot overflow. */
    return now.QuadPart / frequency.QuadPart * 1000 +
           now.QuadPart % frequency.QuadPart * 1000 / frequency.QuadPart;
}

bool za_random_bytes(void *buf, size_t len)
{
    return BCryptGenRandom(NULL, buf, (ULONG)len, BCRYPT_USE_SYSTEM_PREFERRED_RNG) >= 0;
}

#else /* POSIX */

#include <errno.h>
#include <signal.h>
#include <time.h>

#if defined(__APPLE__) || defined(__ANDROID__) || defined(__FreeBSD__) || defined(__OpenBSD__) || \
    defined(__NetBSD__) || defined(__DragonFly__)
#define ZA_HAS_ARC4RANDOM 1
#else
#include <fcntl.h>
#include <unistd.h>
#if defined(__linux__) && defined(__has_include)
#if __has_include(<sys/random.h>)
#include <sys/random.h>
#define ZA_HAS_GETRANDOM 1
#endif
#endif
#endif

bool za_mutex_init(za_mutex *mutex) { return pthread_mutex_init(mutex, NULL) == 0; }
void za_mutex_destroy(za_mutex *mutex) { pthread_mutex_destroy(mutex); }
void za_mutex_lock(za_mutex *mutex) { pthread_mutex_lock(mutex); }
void za_mutex_unlock(za_mutex *mutex) { pthread_mutex_unlock(mutex); }

bool za_cond_init(za_cond *cond)
{
#if defined(__APPLE__) /* has no pthread_condattr_setclock; waits are relative */
    return pthread_cond_init(cond, NULL) == 0;
#else
    pthread_condattr_t attr;
    if (pthread_condattr_init(&attr) != 0) {
        return false;
    }
    bool ok = pthread_condattr_setclock(&attr, CLOCK_MONOTONIC) == 0 &&
              pthread_cond_init(cond, &attr) == 0;
    pthread_condattr_destroy(&attr);
    return ok;
#endif
}

void za_cond_destroy(za_cond *cond) { pthread_cond_destroy(cond); }
void za_cond_signal(za_cond *cond) { pthread_cond_signal(cond); }

void za_cond_wait_ms(za_cond *cond, za_mutex *mutex, uint32_t timeout_ms)
{
    struct timespec t;
#if defined(__APPLE__)
    t.tv_sec = (time_t)(timeout_ms / 1000);
    t.tv_nsec = (long)(timeout_ms % 1000) * 1000000L;
    pthread_cond_timedwait_relative_np(cond, mutex, &t);
#else
    clock_gettime(CLOCK_MONOTONIC, &t);
    t.tv_sec += (time_t)(timeout_ms / 1000);
    t.tv_nsec += (long)(timeout_ms % 1000) * 1000000L;
    if (t.tv_nsec >= 1000000000L) {
        t.tv_nsec -= 1000000000L;
        t.tv_sec++;
    }
    pthread_cond_timedwait(cond, mutex, &t);
#endif
}

static void *thread_main(void *start)
{
    run_thread(start);
    return NULL;
}

bool za_thread_start(za_thread *thread, za_thread_fn fn, void *arg)
{
    thread_start *start = malloc(sizeof *start);
    if (start == NULL) {
        return false;
    }
    start->fn = fn;
    start->arg = arg;
    /* Mask asynchronous signals so they stay on the game's threads, but leave
     * synchronous crash signals unmasked so the game's crash handler still runs. */
    sigset_t all, previous;
    sigfillset(&all);
    sigdelset(&all, SIGSEGV);
    sigdelset(&all, SIGBUS);
    sigdelset(&all, SIGFPE);
    sigdelset(&all, SIGILL);
    sigdelset(&all, SIGABRT);
#ifdef SIGTRAP
    sigdelset(&all, SIGTRAP);
#endif
#ifdef SIGSYS
    sigdelset(&all, SIGSYS);
#endif
    pthread_sigmask(SIG_SETMASK, &all, &previous);
    bool ok = pthread_create(thread, NULL, thread_main, start) == 0;
    pthread_sigmask(SIG_SETMASK, &previous, NULL);
    if (!ok) {
        free(start);
    }
    return ok;
}

void za_thread_join(za_thread thread) { pthread_join(thread, NULL); }

int64_t za_now_ms(void)
{
    struct timespec t;
    clock_gettime(CLOCK_MONOTONIC, &t);
    return (int64_t)t.tv_sec * 1000 + t.tv_nsec / 1000000;
}

#if defined(ZA_HAS_ARC4RANDOM)

bool za_random_bytes(void *buf, size_t len)
{
    arc4random_buf(buf, len);
    return true;
}

#else

static bool read_urandom(unsigned char *p, size_t len)
{
    int fd;
    do {
        fd = open("/dev/urandom", O_RDONLY | O_CLOEXEC);
    } while (fd < 0 && errno == EINTR);
    if (fd < 0) {
        return false;
    }
    while (len > 0) {
        ssize_t n = read(fd, p, len);
        if (n > 0) {
            p += n;
            len -= (size_t)n;
        } else if (n == 0 || errno != EINTR) {
            break;
        }
    }
    close(fd);
    return len == 0;
}

bool za_random_bytes(void *buf, size_t len)
{
    unsigned char *p = buf;
#if defined(ZA_HAS_GETRANDOM)
    while (len > 0) {
        ssize_t n = getrandom(p, len, 0);
        if (n > 0) {
            p += n;
            len -= (size_t)n;
        } else if (n == 0 || errno != EINTR) {
            break; /* e.g. ENOSYS on an old kernel: use the device instead */
        }
    }
#endif
    return len == 0 || read_urandom(p, len);
}

#endif /* ZA_HAS_ARC4RANDOM */

#endif /* POSIX */
