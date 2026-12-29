/* Usage: zeroaggro_analytics_tests [wire|client|transport]; default: all.
 * ZA_TESTDATA_DIR in the environment overrides the fixture directory. */
#include "test.h"
#include "za_platform.h"

#include <string.h>

int test_failures;

void test_sleep_ms(uint32_t ms)
{
    int64_t end = za_now_ms() + ms;
    za_mutex mutex;
    za_cond never;
    za_mutex_init(&mutex);
    za_cond_init(&never);
    za_mutex_lock(&mutex);
    for (int64_t now = za_now_ms(); now < end; now = za_now_ms()) {
        za_cond_wait_ms(&never, &mutex, (uint32_t)(end - now));
    }
    za_mutex_unlock(&mutex);
    za_cond_destroy(&never);
    za_mutex_destroy(&mutex);
}

int main(int argc, char **argv)
{
    const char *suite = argc > 1 ? argv[1] : "all";
    bool all = strcmp(suite, "all") == 0;
    bool known = all;
    if (all || strcmp(suite, "wire") == 0) {
        known = true;
        run_wire_tests();
    }
    if (all || strcmp(suite, "client") == 0) {
        known = true;
        run_client_tests();
    }
    if (all || strcmp(suite, "transport") == 0) {
        known = true;
        run_transport_tests();
    }
    if (!known) {
        fprintf(stderr, "unknown suite %s\n", suite);
        return 2;
    }
    printf("%s: %d failure(s)\n", suite, test_failures);
    return test_failures == 0 ? 0 : 1;
}
