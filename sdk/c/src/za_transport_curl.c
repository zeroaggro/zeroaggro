/* Built-in transport for everything but Windows: libcurl, or none. */
#include "za_transport.h"

#if !defined(_WIN32)

#if defined(ZA_HAS_CURL)

#include <curl/curl.h>
#include <pthread.h>
#include <stdio.h>

static pthread_once_t curl_once = PTHREAD_ONCE_INIT;
static bool curl_ready;

static void init_curl(void) { curl_ready = curl_global_init(CURL_GLOBAL_DEFAULT) == CURLE_OK; }

static size_t discard(char *data, size_t size, size_t count, void *userdata)
{
    (void)data;
    (void)userdata;
    return size * count;
}

/* Appends a header; on failure frees the list and returns NULL. */
static struct curl_slist *add_header(struct curl_slist *list, const char *header)
{
    struct curl_slist *extended = curl_slist_append(list, header);
    if (extended == NULL) {
        curl_slist_free_all(list);
    }
    return extended;
}

static int curl_post(const char *url, const char *auth_header, const char *body, size_t body_len,
                     uint32_t timeout_ms, void *userdata)
{
    (void)userdata;
    char authorization[128];
    int n = snprintf(authorization, sizeof authorization, "Authorization: %s", auth_header);
    if (n < 0 || (size_t)n >= sizeof authorization) {
        return -1;
    }

    /* An empty "Expect:" stops curl from waiting for "100 Continue". */
    struct curl_slist *headers = add_header(NULL, authorization);
    if (headers != NULL) {
        headers = add_header(headers, "Content-Type: application/json");
    }
    if (headers != NULL) {
        headers = add_header(headers, "Expect:");
    }
    if (headers == NULL) {
        return -1;
    }
    CURL *curl = curl_easy_init();
    if (curl == NULL) {
        curl_slist_free_all(headers);
        return -1;
    }

    long status = -1;
    /* Redirects, cookies and .netrc are off by default in libcurl. */
    bool ok = curl_easy_setopt(curl, CURLOPT_URL, url) == CURLE_OK &&
              curl_easy_setopt(curl, CURLOPT_HTTPHEADER, headers) == CURLE_OK &&
              curl_easy_setopt(curl, CURLOPT_POSTFIELDS, body) == CURLE_OK &&
              curl_easy_setopt(curl, CURLOPT_POSTFIELDSIZE_LARGE, (curl_off_t)body_len) == CURLE_OK &&
              curl_easy_setopt(curl, CURLOPT_TIMEOUT_MS, (long)timeout_ms) == CURLE_OK &&
              curl_easy_setopt(curl, CURLOPT_NOSIGNAL, 1L) == CURLE_OK &&
              curl_easy_setopt(curl, CURLOPT_WRITEFUNCTION, discard) == CURLE_OK;
#if defined(CURLOPT_QUICK_EXIT)
    /* Do not block curl_easy_cleanup waiting for a timed-out resolver thread. */
    (void)curl_easy_setopt(curl, CURLOPT_QUICK_EXIT, 1L);
#endif
    if (ok && curl_easy_perform(curl) == CURLE_OK) {
        curl_easy_getinfo(curl, CURLINFO_RESPONSE_CODE, &status);
    }
    curl_easy_cleanup(curl);
    curl_slist_free_all(headers);
    return (int)status;
}

za_http_post_fn za_builtin_transport(void)
{
    pthread_once(&curl_once, init_curl);
    return curl_ready ? curl_post : NULL;
}

#else

za_http_post_fn za_builtin_transport(void) { return NULL; }

#endif /* ZA_HAS_CURL */

#else

/* ISO C forbids an empty translation unit. */
typedef int za_transport_curl_unused;

#endif
