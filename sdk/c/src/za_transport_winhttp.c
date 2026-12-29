/* Built-in transport for Windows: WinHTTP.
 *
 * WinHTTP's own timeouts apply to each phase (and each address) separately, so
 * a synchronous request can take several times the configured limit. This uses
 * the asynchronous mode and one deadline for the whole request instead. */
#include "za_transport.h"

#if defined(_WIN32)

#ifndef WIN32_LEAN_AND_MEAN
#define WIN32_LEAN_AND_MEAN
#endif
#include <windows.h>
#include <winhttp.h>

#include <stdlib.h>
#include <string.h>

/* Shared with the status callback. It lives on the stack of winhttp_post(),
 * which waits for HANDLE_CLOSING, the last callback, before it returns. */
typedef struct request_state {
    HANDLE step;         /* auto-reset: the current step finished or failed */
    HANDLE closed;       /* no further callback will come */
    volatile LONG failed;
} request_state;

static void CALLBACK on_status(HINTERNET handle, DWORD_PTR context, DWORD status, LPVOID info,
                               DWORD info_len)
{
    (void)handle;
    (void)info;
    (void)info_len;
    request_state *state = (request_state *)context;
    if (state == NULL) {
        return;
    }
    switch (status) {
    case WINHTTP_CALLBACK_STATUS_SENDREQUEST_COMPLETE:
    case WINHTTP_CALLBACK_STATUS_HEADERS_AVAILABLE:
        SetEvent(state->step);
        break;
    case WINHTTP_CALLBACK_STATUS_REQUEST_ERROR:
        InterlockedExchange(&state->failed, 1);
        SetEvent(state->step);
        break;
    case WINHTTP_CALLBACK_STATUS_HANDLE_CLOSING:
        SetEvent(state->closed);
        break;
    default:
        break;
    }
}

/* Waits for the step that was just started, until the deadline. */
static bool wait_step(request_state *state, ULONGLONG deadline)
{
    ULONGLONG now = GetTickCount64();
    DWORD left = now < deadline ? (DWORD)(deadline - now) : 0;
    return WaitForSingleObject(state->step, left) == WAIT_OBJECT_0 && state->failed == 0;
}

static wchar_t *to_wide(const char *s)
{
    int n = MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, s, -1, NULL, 0);
    wchar_t *wide = n > 0 ? malloc((size_t)n * sizeof *wide) : NULL;
    if (wide != NULL) {
        MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, s, -1, wide, n);
    }
    return wide;
}

static HINTERNET open_session(void)
{
#if defined(WINHTTP_ACCESS_TYPE_AUTOMATIC_PROXY)
    HINTERNET session = WinHttpOpen(L"zeroaggro-analytics", WINHTTP_ACCESS_TYPE_AUTOMATIC_PROXY,
                                    WINHTTP_NO_PROXY_NAME, WINHTTP_NO_PROXY_BYPASS,
                                    WINHTTP_FLAG_ASYNC);
    if (session != NULL) {
        return session;
    }
#endif
    /* Before Windows 8.1. */
    return WinHttpOpen(L"zeroaggro-analytics", WINHTTP_ACCESS_TYPE_DEFAULT_PROXY,
                       WINHTTP_NO_PROXY_NAME, WINHTTP_NO_PROXY_BYPASS, WINHTTP_FLAG_ASYNC);
}

/* Sends the request and returns the status code or -1. */
static int run_request(HINTERNET request, request_state *state, const wchar_t *auth,
                       const char *body, size_t body_len, ULONGLONG deadline)
{
    /* No cookies, no redirects (they would carry the key elsewhere) and no
     * automatic log-on with the Windows user's credentials. No keep-alive:
     * WinHTTP would hold the idle connection open even after the session handle
     * is closed, and so after consent was revoked or the client destroyed. */
    DWORD disable = WINHTTP_DISABLE_COOKIES | WINHTTP_DISABLE_REDIRECTS |
                    WINHTTP_DISABLE_AUTHENTICATION | WINHTTP_DISABLE_KEEP_ALIVE;
    DWORD_PTR context = (DWORD_PTR)state;
    const DWORD add = WINHTTP_ADDREQ_FLAG_ADD | WINHTTP_ADDREQ_FLAG_REPLACE;
    DWORD status = 0;
    DWORD size = sizeof status;

    if (!WinHttpSetOption(request, WINHTTP_OPTION_DISABLE_FEATURE, &disable, sizeof disable) ||
        !WinHttpAddRequestHeaders(request, auth, (DWORD)-1, add) ||
        !WinHttpAddRequestHeaders(request, L"Content-Type: application/json", (DWORD)-1, add) ||
        !WinHttpSendRequest(request, WINHTTP_NO_ADDITIONAL_HEADERS, 0, (LPVOID)body,
                            (DWORD)body_len, (DWORD)body_len, context) ||
        !wait_step(state, deadline) ||
        !WinHttpReceiveResponse(request, NULL) ||
        !wait_step(state, deadline) ||
        !WinHttpQueryHeaders(request, WINHTTP_QUERY_STATUS_CODE | WINHTTP_QUERY_FLAG_NUMBER,
                             WINHTTP_HEADER_NAME_BY_INDEX, &status, &size,
                             WINHTTP_NO_HEADER_INDEX)) {
        return -1;
    }
    return (int)status;
}

static int winhttp_post(const char *url, const char *auth_header, const char *body,
                        size_t body_len, uint32_t timeout_ms, void *userdata)
{
    (void)userdata;
    static const char prefix[] = "Authorization: ";
    ULONGLONG deadline = GetTickCount64() + timeout_ms;
    int result = -1;
    request_state state = {NULL, NULL, 0};
    HINTERNET session = NULL, connection = NULL, request = NULL;
    wchar_t *host = NULL, *auth = NULL;
    char authorization[128];
    wchar_t *wide_url = to_wide(url);
    URL_COMPONENTS parts;

    size_t auth_len = strlen(auth_header);
    if (wide_url == NULL || sizeof prefix + auth_len > sizeof authorization) {
        goto done;
    }
    memcpy(authorization, prefix, sizeof prefix - 1);
    memcpy(authorization + sizeof prefix - 1, auth_header, auth_len + 1);
    auth = to_wide(authorization);

    /* Pointers into wide_url. The path includes the query, if any. */
    memset(&parts, 0, sizeof parts);
    parts.dwStructSize = sizeof parts;
    parts.dwHostNameLength = (DWORD)-1;
    parts.dwUrlPathLength = (DWORD)-1;
    if (auth == NULL || !WinHttpCrackUrl(wide_url, 0, 0, &parts)) {
        goto done;
    }
    host = calloc((size_t)parts.dwHostNameLength + 1, sizeof *host);
    state.step = CreateEventW(NULL, FALSE, FALSE, NULL);
    state.closed = CreateEventW(NULL, TRUE, FALSE, NULL);
    if (host == NULL || state.step == NULL || state.closed == NULL) {
        goto done;
    }
    memcpy(host, parts.lpszHostName, parts.dwHostNameLength * sizeof *host);

    session = open_session();
    if (session == NULL) {
        goto done;
    }
    connection = WinHttpConnect(session, host, parts.nPort, 0);
    if (connection == NULL) {
        goto done;
    }
    request = WinHttpOpenRequest(connection, L"POST", parts.lpszUrlPath, NULL, WINHTTP_NO_REFERER,
                                 WINHTTP_DEFAULT_ACCEPT_TYPES,
                                 parts.nScheme == INTERNET_SCHEME_HTTPS ? WINHTTP_FLAG_SECURE : 0);
    if (request == NULL) {
        goto done;
    }
    /* Set the context and the callback before anything can call back, so that
     * HANDLE_CLOSING always arrives and always finds `state`. */
    DWORD_PTR context = (DWORD_PTR)&state;
    if (WinHttpSetOption(request, WINHTTP_OPTION_CONTEXT_VALUE, &context, sizeof context) &&
        WinHttpSetStatusCallback(request, on_status,
                                 WINHTTP_CALLBACK_FLAG_ALL_COMPLETIONS |
                                     WINHTTP_CALLBACK_FLAG_HANDLES,
                                 0) != WINHTTP_INVALID_STATUS_CALLBACK) {
        result = run_request(request, &state, auth, body, body_len, deadline);
        /* Closing cancels whatever is still pending. The body, `state` and this
         * DLL must stay valid until WinHTTP is done with them. */
        WinHttpCloseHandle(request);
        WaitForSingleObject(state.closed, INFINITE);
    } else {
        WinHttpCloseHandle(request);
    }

done:
    if (connection != NULL) {
        WinHttpCloseHandle(connection);
    }
    if (session != NULL) {
        WinHttpCloseHandle(session);
    }
    if (state.step != NULL) {
        CloseHandle(state.step);
    }
    if (state.closed != NULL) {
        CloseHandle(state.closed);
    }
    free(host);
    free(auth);
    free(wide_url);
    return result;
}

za_http_post_fn za_builtin_transport(void) { return winhttp_post; }

#else

/* ISO C forbids an empty translation unit. */
typedef int za_transport_winhttp_unused;

#endif
