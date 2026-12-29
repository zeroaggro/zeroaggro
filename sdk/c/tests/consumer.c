/* Uses the shared library the way a game does. Also compiled as C++. */
#include "zeroaggro_analytics.h"

#include <stdio.h>
#include <string.h>

static int requests; /* read after za_client_destroy() has joined the thread */

static int count_request(const char *url, const char *auth_header, const char *body,
                         size_t body_len, uint32_t timeout_ms, void *userdata)
{
    (void)timeout_ms;
    (void)userdata;
    if (strcmp(url, ZA_DEFAULT_ENDPOINT) == 0 &&
        strcmp(auth_header, "Bearer za_pub_0123456789abcdef0123456789abcdef") == 0 &&
        strlen(body) == body_len && strstr(body, "\"props\":{\"count\":1,\"item\":\"sword\"}") != NULL) {
        requests++;
    }
    return 204;
}

int main(void)
{
    za_options opts = za_options_default("za_pub_0123456789abcdef0123456789abcdef", "1.0.0");
    opts.http_post = count_request;
    za_client *analytics = za_client_create(&opts);
    if (za_client_get_consent(analytics) == ZA_CONSENT_UNDECIDED) {
        za_client_set_consent(analytics, ZA_CONSENT_ACCEPTED);
    }

    za_client_level_start(analytics, "1-1", 1, NULL, 0);
    za_client_level_end(analytics, "1-1", ZA_OUTCOME_PASS, -1, 0, NULL, 0);
    za_prop props[] = {za_prop_str("item", "sword"), za_prop_num("count", 1)};
    za_client_track(analytics, "shop.purchase", props, 2);
    za_client_flush(NULL);
    za_client_destroy(analytics);

    /* Every other exported function, so that a missing export fails to link. */
    za_event event = {1, "session.start", 0, NULL, 0};
    za_batch batch = {"00000000-0000-4000-8000-000000000000", "", ZA_OS_WEB, &event, 1};
    size_t len = 0;
    bool ok = requests == 1 && za_encode_batch(&batch, NULL, 0, &len) == ZA_OK && len == 154 &&
              za_validate_public_key("za_pub_") == ZA_ERR_INVALID_FORMAT &&
              za_validate_event_name("a") == ZA_OK && za_validate_prop_key("a") == ZA_OK &&
              za_validate_game_version("1") == ZA_OK && za_validate_prop_string("a") == ZA_OK;
    if (!ok) {
        fprintf(stderr, "consumer failed: %d requests, %u bytes\n", requests, (unsigned)len);
    }
    return ok ? 0 : 1;
}
