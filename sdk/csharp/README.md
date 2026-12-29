# ZeroAggro.Analytics for .NET

A small client for ZeroAggro's anonymous game and app analytics. It has no dependencies, works with
NativeAOT and trimming, and builds for `net8.0` and `netstandard2.0`.

It implements version 1 of the [analytics HTTP API](https://zeroaggro.com/docs/analytics). The tests pin it
to the contract's golden fixtures in [`public/pkg/analytics/testdata`](../../pkg/analytics/testdata).

## Build

You need the .NET 8 SDK or later.

```sh
cd public/sdk/csharp
dotnet build -c Release
dotnet test -c Release
```

The result is in `src/ZeroAggro.Analytics/bin/Release/<framework>/`: `ZeroAggro.Analytics.dll` and
`ZeroAggro.Analytics.xml`, the documentation your IDE shows. Reference the DLL and keep the XML file
next to it:

```xml
<Reference Include="ZeroAggro.Analytics" HintPath="libs/ZeroAggro.Analytics.dll" />
```

To run the tests against the `netstandard2.0` build, add `-p:SdkFramework=netstandard2.0`.

## Quickstart

```csharp
using ZeroAggro.Analytics;

var options = new AnalyticsOptions("za_pub_…", "0.4.2"); // your app's public key, your game's version
var analytics = new AnalyticsClient(options);

// Nothing is recorded or sent until the player agrees.
if (playerAgreed)
    analytics.SetConsent(AnalyticsConsent.Accepted);

analytics.LevelStart("1-1");
analytics.LevelEnd("1-1", LevelOutcome.Pass); // duration and attempt come from LevelStart

analytics.Track("shop.buy", new AnalyticsProps().Add("item", "sword").Add("count", 1));

analytics.Dispose(); // on shutdown: ends the session and sends what is queued
```

Create one client per launch. All members are thread-safe, and only `Flush` and `Dispose` wait.

## Consent and privacy

- A new client is `Undecided`. It has no session ID, ignores events and opens no connection.
- `SetConsent(AnalyticsConsent.Accepted)` creates a random session ID and records `session.start`.
- `Declined` and `Undecided` immediately forget the session ID and all unsent events, and abort a
  request in flight. Accepting again starts a new, unrelated session.
- The client stores nothing on disk. Your game remembers the player's decision and calls
  `SetConsent` at the next launch.
- A batch contains the session ID, the game version, the OS family and your events. There is no
  user, device or install ID. Requests carry no cookies, user agent or trace headers.
- Never put personal data into level names, event names or props.

## Events

| Event | Recorded by | Props |
| --- | --- | --- |
| `session.start` | `SetConsent(Accepted)` | |
| `session.heartbeat` | the client, every 60 seconds | |
| `session.end` | `Dispose` | `duration_ms` |
| `level.start` | `LevelStart` | `level`, `attempt` |
| `level.end` | `LevelEnd` | `level`, `outcome`, `duration_ms`, `attempt` |

`LevelEnd` takes `duration_ms` and `attempt` from the matching `LevelStart` unless you pass them. The
timer includes pauses, so pass `durationMs` if your game can be paused. Both methods accept extra
props, and leave out invalid ones.

`Track` records anything else. An event that breaks one of these rules is ignored as a whole:

| | Rule |
| --- | --- |
| Event name | 1 to 64 characters from `a-z 0-9 . _ -`, starting with a letter or digit |
| Props | at most 16 per event |
| Prop key | 1 to 32 characters, same pattern as names |
| String value | at most 64 bytes of UTF-8, no control characters |
| Number value | finite; integers beyond ±2^53 lose precision, so send those as strings |

The server stores at most 500 events per session, heartbeats included.

## Settings

| `AnalyticsOptions` | Default | |
| --- | --- | --- |
| `Endpoint` | `https://in.zeroaggro.com/api/v1/analytics/ingest` | |
| `OsFamily` | `Auto` | Set it yourself on engines that report Android or iOS as Linux or macOS. |
| `FlushInterval` | 30 s | 50 waiting events are sent earlier. |
| `HeartbeatInterval` | 60 s | |
| `RequestTimeout` | 10 s | |
| `MaxQueueCapacity` | 256 | When the queue is full, the oldest event is dropped. |
| `HttpMessageHandler` | none | Your own HTTP stack, or a fake one in tests. You dispose it. |

## Errors and network behavior

Analytics never disturbs the game: no call throws because of events, settings, the network or the
server. The only exception is an `ArgumentNullException` for `new AnalyticsClient(null)`.

- **Malformed key, game version or endpoint:** the client stays disabled and sends nothing. If no
  data arrives, check these three first.
- **`401`:** the key is unknown, disabled or rotated. The client stops for the rest of the session.
- **Any other error, a timeout or no connection:** the batch is dropped and never retried.
- **`Flush`** waits 2 seconds by default. **`Dispose`** waits about 2 seconds at most.
- **WebAssembly:** a single-threaded browser app cannot wait, so events recorded just before
  `Dispose` may be lost.
