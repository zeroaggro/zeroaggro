# ZeroAggro Analytics SDK for C

Anonymous, opt-in analytics for games and apps, in plain C11.

- **Small and standalone.** One header, one library, no third-party
  dependencies. HTTP goes through WinHTTP on Windows, through libcurl elsewhere
  if you have it, or through your own callback.
- **Works from any language with a C FFI.** Shared library
  (`zeroaggro_analytics.dll`, `libzeroaggro_analytics.so`,
  `libzeroaggro_analytics.dylib`) or static library, with an `extern "C"` header.
- **Never blocks the game.** Tracking calls only queue. A background thread
  encodes and sends.
- **Private by default.** Nothing is recorded or sent before the player agrees.

The wire format is described in the
[Analytics API reference](https://zeroaggro.com/docs/analytics). Every function is
documented in [`include/zeroaggro_analytics.h`](include/zeroaggro_analytics.h).

## Quickstart

```c
#include <zeroaggro_analytics.h>

int main(void)
{
    za_options opts = za_options_default("za_pub_0123456789abcdef0123456789abcdef", "1.0.0");
    za_client *analytics = za_client_create(&opts); /* NULL if an option is invalid */

    /* Ask the player, save the answer with your settings, and pass it on at
     * every launch. Until then nothing is recorded or sent. */
    za_client_set_consent(analytics, ZA_CONSENT_ACCEPTED);

    za_client_level_start(analytics, "1-1", 1, NULL, 0);
    /* ... play ... Here -1 and 0 mean: use the time and attempt of the start. */
    za_client_level_end(analytics, "1-1", ZA_OUTCOME_PASS, -1, 0, NULL, 0);

    za_prop props[] = {za_prop_str("item", "sword"), za_prop_num("count", 1),
                       za_prop_bool("on_sale", true)};
    za_client_track(analytics, "shop.purchase", props, 3);

    za_client_destroy(analytics); /* sends session.end; waits at most about opts.timeout_ms */
    return 0;
}
```

The key is the **public ingest key** of your analytics app. It can only send
events, so it may ship inside the game.

Every function accepts a `NULL` client and then does nothing, so the game keeps
running if `za_client_create` fails. The tracking calls return a `za_error`,
which is worth checking during development: anything but `ZA_OK` means that the
event was not recorded.

## Build

You need CMake 3.16 or newer and a C11 compiler.

### Windows, MSVC

```bat
cmake -S . -B build
cmake --build build --config Release
ctest --test-dir build -C Release --output-on-failure
```

This gives `zeroaggro_analytics.dll` with its import library
`zeroaggro_analytics.lib`, and the static `zeroaggro_analytics_static.lib`.

### Windows, MinGW-w64

```sh
cmake -S . -B build -G "MinGW Makefiles"
cmake --build build
ctest --test-dir build --output-on-failure
```

To cross-compile from Linux:

```sh
cmake -S . -B build-win -DCMAKE_SYSTEM_NAME=Windows \
  -DCMAKE_C_COMPILER=x86_64-w64-mingw32-gcc -DCMAKE_CXX_COMPILER=x86_64-w64-mingw32-g++
cmake --build build-win
```

The DLL needs only libraries that are part of Windows.

### Linux and macOS

```sh
cmake -S . -B build
cmake --build build
ctest --test-dir build --output-on-failure
```

This gives `libzeroaggro_analytics.so` or `.dylib`, and `libzeroaggro_analytics.a`.
Install the libcurl development package first if you want the built-in
transport (`libcurl4-openssl-dev` on Debian and Ubuntu; macOS has it).

### CMake options

| Option | Default | Meaning |
| --- | --- | --- |
| `ZA_BUILD_TESTS` | `ON` | Build the test suite. |
| `ZA_ENABLE_CURL` | `ON` if libcurl is found | Built-in transport on Linux and macOS. When `OFF`, every client needs its own `http_post`. |
| `ZA_WARNINGS_AS_ERRORS` | `OFF` | Fail the build on a compiler warning. |

### Use it in your project

With CMake:

```cmake
set(ZA_BUILD_TESTS OFF)
add_subdirectory(third_party/zeroaggro_analytics)
target_link_libraries(game PRIVATE zeroaggro_analytics) # or zeroaggro_analytics_static
```

Without CMake, compile `src/*.c` with `include/` on the include path and define
`ZA_STATIC`. On Windows, link `winhttp` and `bcrypt`. Elsewhere, link pthreads,
and define `ZA_HAS_CURL` and link `curl` for the built-in transport.

On Windows, code that links the **static** library must define `ZA_STATIC`
before including the header. The CMake target does that for you.

## Custom transport

Set `http_post` to send the batches with your engine's HTTP client. It runs on
the SDK's background thread, one call at a time, and may block.

```c
static int my_post(const char *url, const char *auth_header, const char *body,
                   size_t body_len, uint32_t timeout_ms, void *userdata)
{
    my_engine *engine = userdata;
    my_request *req = my_http_post(engine, url);
    my_http_header(req, "Authorization", auth_header); /* "Bearer za_pub_..." */
    my_http_header(req, "Content-Type", "application/json");
    my_http_body(req, body, body_len);

    int status = my_http_send(req, timeout_ms); /* wait for the response */
    my_http_free(req);
    return status; /* 204, 401, 429, ... or -1 if there was no response */
}

za_options opts = za_options_default(key, version);
opts.http_post = my_post;
opts.http_userdata = engine;
```

A transport must:

- return within about `timeout_ms`, because `za_client_destroy` waits for it;
- not call `za_client_destroy`;
- not follow redirects, retry, send cookies, or add device or user details;
- copy what it wants to keep, because the pointers are valid only during the call.

## Consent and privacy

- **Opt-in.** A new client is `ZA_CONSENT_UNDECIDED`. Without
  `ZA_CONSENT_ACCEPTED` there is no session ID, no queue and no network request.
- **Anonymous session.** Accepting creates a random UUID v4 from the operating
  system's secure random generator. It lives in memory only. The SDK has no
  user, device or install ID and never reads one.
- **Revoking is immediate.** `ZA_CONSENT_DECLINED` wipes the session ID, the
  open levels and all queued events before the call returns, and sends nothing
  more. Only a request that is already on its way cannot be recalled. Accepting
  again starts a new, unrelated session.
- **Nothing on disk.** The SDK writes no files. You store the player's decision.
- **Little context.** A batch carries the session ID, the game version, the OS
  family (such as `windows`) and the events. Events carry the time since the
  session started, not the time of day.

Your part: do not put names, email addresses, account IDs, chat text or other
personal data into event names, props, level names or the game version.

## Behaviour

| Topic | What happens |
| --- | --- |
| Automatic events | `session.start` on consent, `session.heartbeat` after 60 s without events, `session.end` on destroy. |
| Sending | After 30 s, at 50 queued events, or on `za_client_flush`. A batch has at most 50 events and 64 KiB. |
| Full queue | At most 256 events are kept. The oldest is dropped; `seq` keeps counting, so the gap is visible. |
| Response 2xx | The batch is done. |
| Response 401 | The key is not valid. The session stops and the queue is wiped. |
| Other responses, or none | The batch is dropped, not retried. The next one is tried as usual. |
| Shutdown | `za_client_destroy` waits at most about `timeout_ms` and gives up after the first failed request. |
| Threads | Every function may be called from any thread. `za_client_destroy` must be the last call. |

Intervals, timeout and queue size are fields of `za_options`.

### Limits

Lengths are in UTF-8 **bytes**.

| Value | Rule |
| --- | --- |
| Event name | `^[a-z0-9][a-z0-9._-]{0,63}$`; do not use the `session.*` and `level.*` names above |
| Prop key | `^[a-z0-9][a-z0-9_.-]{0,31}$`, unique within an event |
| String prop, level name | up to 64 bytes, no control characters |
| Number prop | a finite double; integers are exact up to 2^53 |
| Props per event | 16. Automatic ones count: 14 are free on `level_start`, 12 on `level_end`. |
| Game version | up to 32 printable ASCII characters |

The `za_validate_*` functions check single values. `za_encode_batch` gives you
the canonical JSON for a batch if you want to bring your own client.

## Tests

`ctest` runs these suites. They need no network beyond the loopback interface.

- `wire` compares the encoder byte for byte with the shared fixtures in
  [`public/pkg/analytics/testdata`](../../pkg/analytics/testdata) and checks
  every validation rule.
- `client` runs the client against a mock transport: consent, levels, queue,
  errors, shutdown and concurrency.
- `transport` runs the built-in transport against a local HTTP server.
- `zeroaggro_analytics_consumer_c` and `_cpp` use the shared library from C
  and, if there is a compiler for it, C++.

With sanitizers:

```sh
SAN="-fsanitize=address,undefined"
cmake -S . -B build-asan -DCMAKE_BUILD_TYPE=Debug -DZA_WARNINGS_AS_ERRORS=ON \
  -DCMAKE_C_FLAGS="$SAN" -DCMAKE_CXX_FLAGS="$SAN"
cmake --build build-asan
ctest --test-dir build-asan --output-on-failure
```
