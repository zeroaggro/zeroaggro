/* The built-in transport (WinHTTP or libcurl) against a plain HTTP server on
 * the loopback interface. */
#if !defined(_WIN32) && !defined(_GNU_SOURCE)
#define _GNU_SOURCE 1 /* sockets, which -std=c11 hides */
#endif

#include "test.h"
#include "zeroaggro_analytics.h"

#include <stdlib.h>
#include <string.h>

#define KEY "za_pub_0123456789abcdef0123456789abcdef"

#if defined(_WIN32) || defined(ZA_HAS_CURL)

#if defined(_WIN32)
#include <winsock2.h>
#include <ws2tcpip.h>
typedef SOCKET socket_t;
#define NO_SOCKET INVALID_SOCKET
#define close_socket closesocket
#else
#include <arpa/inet.h>
#include <netinet/in.h>
#include <sys/socket.h>
#include <unistd.h>
typedef int socket_t;
#define NO_SOCKET (-1)
#define close_socket close
#endif

#include "za_platform.h"

/* Answers `expected` requests, one connection each, then stops. It waits for
 * the client to close each connection, so a transport that leaves connections
 * open makes the test time out. */
typedef struct server {
    socket_t listener;
    za_thread thread;
    char url[64];
    const char *reply; /* NULL: never answer, wait for the client to give up */
    int expected;
    int served;
    char request[4096]; /* the last one */
} server;

static void read_request(socket_t s, char *buf, size_t cap)
{
    size_t len = 0, total = cap;
    while (len + 1 < cap && len < total) {
        int n = (int)recv(s, buf + len, (int)(cap - 1 - len), 0);
        if (n <= 0) {
            break;
        }
        len += (size_t)n;
        buf[len] = '\0';
        const char *end = strstr(buf, "\r\n\r\n");
        const char *length = strstr(buf, "Content-Length: ");
        if (end != NULL && length != NULL) {
            char *num_end = NULL;
            unsigned long body = strtoul(length + 16, &num_end, 10);
            if (num_end != length + 16) {
                total = (size_t)(end - buf) + 4 + (size_t)body;
            }
        }
    }
    buf[len] = '\0';
}

static void serve(void *arg)
{
    server *s = arg;
    while (s->served < s->expected) {
        socket_t client = accept(s->listener, NULL, NULL);
        if (client == NO_SOCKET) {
            return;
        }
        read_request(client, s->request, sizeof s->request);
        if (s->reply != NULL) {
            send(client, s->reply, (int)strlen(s->reply), 0);
        }
        char byte;
        while (recv(client, &byte, 1, 0) > 0) { /* until the client hangs up */
        }
        close_socket(client);
        s->served++;
    }
}

static void server_start(server *s, const char *reply, int expected)
{
    memset(s, 0, sizeof *s);
    s->reply = reply;
    s->expected = expected;
    struct sockaddr_in addr;
    memset(&addr, 0, sizeof addr);
    addr.sin_family = AF_INET;
    addr.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
    socklen_t size = sizeof addr;
    s->listener = socket(AF_INET, SOCK_STREAM, 0);
    CHECK(s->listener != NO_SOCKET);
    CHECK(bind(s->listener, (struct sockaddr *)&addr, sizeof addr) == 0);
    CHECK(listen(s->listener, 4) == 0);
    CHECK(getsockname(s->listener, (struct sockaddr *)&addr, &size) == 0);
    snprintf(s->url, sizeof s->url, "http://127.0.0.1:%u/api/v1/ingest?x=1",
             (unsigned)ntohs(addr.sin_port));
    CHECK(za_thread_start(&s->thread, serve, s));
}

/* Waits until all expected requests were served. */
static void server_stop(server *s)
{
    za_thread_join(s->thread);
    close_socket(s->listener);
}

/* A client with the built-in transport and a running session. */
static za_client *start_session(const char *url, uint32_t timeout_ms)
{
    za_options opts = za_options_default(KEY, "1.0.0");
    opts.endpoint = url;
    opts.timeout_ms = timeout_ms;
    za_client *c = za_client_create(&opts);
    CHECK(c != NULL);
    za_client_set_consent(c, ZA_CONSENT_ACCEPTED);
    return c;
}

static void test_request_on_the_wire(void)
{
    server s;
    server_start(&s, "HTTP/1.1 204 No Content\r\nSet-Cookie: a=b\r\n\r\n", 1);
    za_client *c = start_session(s.url, 10000);
    za_prop prop = za_prop_str("item", "Schl\xc3\xbcssel");
    CHECK(za_client_track(c, "shop.purchase", &prop, 1) == ZA_OK);
    za_client_destroy(c);
    server_stop(&s);
    CHECK(strncmp(s.request, "POST /api/v1/ingest?x=1 HTTP/1.1\r\n", 34) == 0);
    CHECK(strstr(s.request, "\r\nAuthorization: Bearer " KEY "\r\n") != NULL);
    CHECK(strstr(s.request, "\r\nContent-Type: application/json\r\n") != NULL);
    CHECK(strstr(s.request, "Cookie") == NULL);
    CHECK(strstr(s.request, "Expect") == NULL);
    const char *body = strstr(s.request, "\r\n\r\n");
    CHECK(body != NULL && strncmp(body + 4, "{\"v\":1,\"session_id\":\"", 21) == 0);
    CHECK(strstr(s.request, "\"props\":{\"item\":\"Schl\xc3\xbcssel\"}") != NULL);
    CHECK(strstr(s.request, "\"name\":\"session.end\"") != NULL);
    CHECK(strcmp(s.request + strlen(s.request) - 3, "}]}") == 0);
}

/* The status must reach the client: after a 401 nothing more is sent, after
 * anything else session.end follows. A redirect is not followed. If a client
 * sent fewer requests than expected, the server would wait forever and the
 * test would time out. */
static void test_statuses(void)
{
    static const struct {
        const char *reply;
        int requests;
    } cases[] = {
        {"HTTP/1.1 401 Unauthorized\r\nWWW-Authenticate: Basic\r\nContent-Length: 2\r\n\r\nno", 1},
        {"HTTP/1.1 302 Found\r\nLocation: /elsewhere\r\nContent-Length: 0\r\n\r\n", 2},
        {"HTTP/1.1 429 Too Many Requests\r\nContent-Length: 0\r\n\r\n", 2}};
    for (size_t i = 0; i < 3; i++) {
        server s;
        server_start(&s, cases[i].reply, cases[i].requests);
        za_client *c = start_session(s.url, 2000);
        za_client_flush(c);
        test_sleep_ms(500); /* for the first request to finish */
        int64_t start = za_now_ms();
        za_client_destroy(c);
        int64_t took = za_now_ms() - start;
        if (cases[i].requests == 1) {
            /* A second request would have hung until its timeout, because the
             * server no longer accepts. */
            CHECKF(took < 1000, "case %u took %d ms", (unsigned)i, (int)took);
        }
        server_stop(&s);
        CHECK(strncmp(s.request, "POST /api/v1/ingest?x=1 ", 24) == 0);
        CHECK((strstr(s.request, "session.end") != NULL) == (cases[i].requests == 2));
    }
}

static void test_silent_server_times_out(void)
{
    server s;
    server_start(&s, NULL, 1);
    za_client *c = start_session(s.url, 300);
    int64_t start = za_now_ms();
    za_client_destroy(c);
    int64_t took = za_now_ms() - start;
    CHECKF(took >= 250 && took < 3000, "took %d ms", (int)took);
    server_stop(&s);
}

static void test_refused_connection(void)
{
    server s;
    server_start(&s, NULL, 0); /* only to find a free port */
    server_stop(&s);
    za_client *c = start_session(s.url, 1000);
    int64_t start = za_now_ms();
    za_client_destroy(c);
    CHECK(za_now_ms() - start < 5000);
}

void run_transport_tests(void)
{
#if defined(_WIN32)
    WSADATA data;
    CHECK(WSAStartup(MAKEWORD(2, 2), &data) == 0);
#endif
    RUN(test_request_on_the_wire);
    RUN(test_statuses);
    RUN(test_silent_server_times_out);
    RUN(test_refused_connection);
#if defined(_WIN32)
    WSACleanup();
#endif
}

#else

/* Without a built-in transport a client needs its own. */
static void test_no_builtin_transport(void)
{
    za_options opts = za_options_default(KEY, "1.0.0");
    CHECK(za_client_create(&opts) == NULL);
}

void run_transport_tests(void)
{
    RUN(test_no_builtin_transport);
}

#endif
