/* A minimal test harness: CHECK records a failure and goes on. */
#ifndef ZA_TEST_H
#define ZA_TEST_H

#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>

extern int test_failures;

void test_sleep_ms(uint32_t ms);

#define CHECK(cond)                                                              \
    do {                                                                         \
        if (!(cond)) {                                                           \
            test_failures++;                                                     \
            fprintf(stderr, "%s:%d: CHECK(%s) failed\n", __FILE__, __LINE__, #cond); \
        }                                                                        \
    } while (0)

/* Like CHECK, with a printf-style explanation. */
#define CHECKF(cond, ...)                                                        \
    do {                                                                         \
        if (!(cond)) {                                                           \
            test_failures++;                                                     \
            fprintf(stderr, "%s:%d: CHECK(%s) failed: ", __FILE__, __LINE__, #cond); \
            fprintf(stderr, __VA_ARGS__);                                        \
            fputc('\n', stderr);                                                 \
        }                                                                        \
    } while (0)

#define RUN(test)                                                                \
    do {                                                                         \
        int before_ = test_failures;                                             \
        test();                                                                  \
        printf("%s %s\n", test_failures == before_ ? "ok  " : "FAIL", #test);    \
        fflush(stdout);                                                          \
    } while (0)

void run_wire_tests(void);
void run_client_tests(void);
void run_transport_tests(void);

#endif
