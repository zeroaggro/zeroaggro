using System;
using System.Net.Http;

namespace ZeroAggro.Analytics
{
    /// <summary>
    /// Settings of an <see cref="AnalyticsClient"/>. The client copies them when it is created;
    /// later changes have no effect on it.
    /// </summary>
    /// <remarks>
    /// Nothing here throws. A malformed <see cref="PublicKey"/>, <see cref="GameVersion"/> or
    /// <see cref="Endpoint"/> produces a client that stays disabled: it accepts every call and
    /// never records or sends anything. Numeric settings outside their range are moved to the
    /// nearest allowed value.
    /// </remarks>
    public sealed class AnalyticsOptions
    {
        /// <summary>Creates settings for one analytics app.</summary>
        /// <param name="publicKey">The app's public ingest key, see <see cref="PublicKey"/>.</param>
        /// <param name="gameVersion">The version of your game, see <see cref="GameVersion"/>.</param>
        public AnalyticsOptions(string publicKey, string? gameVersion = null)
        {
            PublicKey = publicKey ?? "";
            GameVersion = gameVersion ?? "";
        }

        /// <summary>
        /// The app's public ingest key: <c>za_pub_</c> and 32 lowercase hex digits. It can only
        /// send events to this one app, so it is safe to ship inside a game.
        /// </summary>
        public string PublicKey { get; }

        /// <summary>
        /// The version of your game: at most 32 printable ASCII characters without a leading or
        /// trailing space. Empty when unknown.
        /// </summary>
        public string GameVersion { get; }

        /// <summary>The ingest endpoint: an absolute <c>https</c> or <c>http</c> URL.</summary>
        public string Endpoint { get; set; } = "https://in.zeroaggro.com/api/v1/analytics/ingest";

        /// <summary>The operating system family to report. Detected by default.</summary>
        public OsFamily OsFamily { get; set; } = OsFamily.Auto;

        /// <summary>
        /// How often queued events are sent (100 ms to 1 day, default 30 s). A full batch of 50
        /// events is sent earlier.
        /// </summary>
        public TimeSpan FlushInterval { get; set; } = TimeSpan.FromSeconds(30);

        /// <summary>
        /// How often <c>session.heartbeat</c> is recorded (100 ms to 1 day, default 60 s), so a
        /// session that crashes still has a duration.
        /// </summary>
        public TimeSpan HeartbeatInterval { get; set; } = TimeSpan.FromSeconds(60);

        /// <summary>How long one HTTP request may take (100 ms to 1 day, default 10 s).</summary>
        public TimeSpan RequestTimeout { get; set; } = TimeSpan.FromSeconds(10);

        /// <summary>
        /// How many events may wait to be sent (1 to 65536, default 256). When the queue is full
        /// the oldest event is dropped.
        /// </summary>
        public int MaxQueueCapacity { get; set; } = 256;

        /// <summary>
        /// Optional HTTP handler for tests or a custom HTTP stack. The caller keeps ownership:
        /// the client never disposes it. It must honor cancellation, and it should neither follow
        /// redirects nor send cookies. When <see langword="null"/>, the client uses its own.
        /// </summary>
        public HttpMessageHandler? HttpMessageHandler { get; set; }
    }
}
