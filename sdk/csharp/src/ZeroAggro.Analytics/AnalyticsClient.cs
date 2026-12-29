using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Runtime.InteropServices;
using System.Threading;
using System.Threading.Tasks;
using ZeroAggro.Analytics.Wire;

namespace ZeroAggro.Analytics
{
    /// <summary>
    /// Records anonymous gameplay events and sends them to ZeroAggro in the background, but only
    /// after the player agreed.
    /// </summary>
    /// <remarks>
    /// <para>
    /// <b>Consent.</b> A new client is <see cref="AnalyticsConsent.Undecided"/>: it has no session
    /// ID, ignores events and opens no connection until <see cref="SetConsent"/> is called with
    /// <see cref="AnalyticsConsent.Accepted"/>. The client does not store the decision; the game
    /// remembers it and passes it on at the next launch.
    /// </para>
    /// <para>
    /// <b>Identity.</b> The session ID is random, exists only in memory and is replaced on every
    /// launch and every renewed consent. No user, device or install ID exists.
    /// </para>
    /// <para>
    /// <b>Failures.</b> No method throws because of events, settings, the network or the server.
    /// Invalid events are ignored, batches that cannot be delivered are dropped without a retry,
    /// and a client with a malformed key, game version or endpoint stays disabled. When the
    /// server rejects the key (401), the client stops for the rest of the session.
    /// </para>
    /// <para>
    /// <b>Threads.</b> All members are thread-safe. Only <see cref="Flush"/> and
    /// <see cref="Dispose"/> wait, for a bounded time.
    /// </para>
    /// </remarks>
    public sealed class AnalyticsClient : IDisposable
    {
        private const string LevelProp = "level";
        private const string AttemptProp = "attempt";
        private const string OutcomeProp = "outcome";
        private const string DurationProp = "duration_ms";
        private const int MaxQueueCapacity = 65536;

        private static readonly TimeSpan MinInterval = TimeSpan.FromMilliseconds(100);
        private static readonly TimeSpan MaxInterval = TimeSpan.FromDays(1);
        private static readonly TimeSpan DefaultFlushTimeout = TimeSpan.FromSeconds(2);
        private static readonly TimeSpan MaxFlushTimeout = TimeSpan.FromMinutes(1);

        // Guards every mutable field and the session's state; pulsed when events settle or the
        // session ends. Never held while sending.
        private readonly object _gate = new object();
        private readonly Transport? _transport; // null: disabled by a malformed setting
        private readonly string _gameVersion;
        private readonly string _osFamily;
        private readonly TimeSpan _flushInterval;
        private readonly TimeSpan _heartbeatInterval;
        private readonly int _capacity;
        private AnalyticsConsent _consent = AnalyticsConsent.Undecided;
        private Session? _session; // null: no consent, disabled, rejected key or disposed
        private bool _disposed;

        /// <summary>
        /// Creates a client that does nothing until the player agrees, see <see cref="SetConsent"/>.
        /// </summary>
        /// <param name="options">The settings. They are copied.</param>
        /// <exception cref="ArgumentNullException"><paramref name="options"/> is null.</exception>
        public AnalyticsClient(AnalyticsOptions options)
        {
            if (options is null)
            {
                throw new ArgumentNullException(nameof(options));
            }
            _gameVersion = options.GameVersion;
            _osFamily = OsFamilyName(options.OsFamily);
            _flushInterval = Clamp(options.FlushInterval, MinInterval, MaxInterval);
            _heartbeatInterval = Clamp(options.HeartbeatInterval, MinInterval, MaxInterval);
            _capacity = Math.Max(1, Math.Min(options.MaxQueueCapacity, MaxQueueCapacity));

            if (WireRules.IsPublicKey(options.PublicKey)
                && WireRules.CheckGameVersion(options.GameVersion) is null
                && Uri.TryCreate(options.Endpoint, UriKind.Absolute, out Uri? endpoint)
                && (endpoint.Scheme == Uri.UriSchemeHttps || endpoint.Scheme == Uri.UriSchemeHttp))
            {
                _transport = new Transport(
                    endpoint,
                    options.PublicKey,
                    Clamp(options.RequestTimeout, MinInterval, MaxInterval),
                    options.HttpMessageHandler);
            }
        }

        /// <summary>
        /// The last decision passed to <see cref="SetConsent"/>. It stays
        /// <see cref="AnalyticsConsent.Accepted"/> when the client is disabled or the server
        /// rejected the key.
        /// </summary>
        public AnalyticsConsent Consent
        {
            get
            {
                lock (_gate)
                {
                    return _consent;
                }
            }
        }

        /// <summary>
        /// Applies the player's decision. Repeating the current decision has no effect.
        /// </summary>
        /// <remarks>
        /// <see cref="AnalyticsConsent.Accepted"/> starts a session with a new random ID and
        /// records <c>session.start</c>. Any other value immediately forgets the session ID, the
        /// level timers and all unsent events, and aborts a request in flight. Accepting again
        /// later starts an unrelated session.
        /// </remarks>
        /// <param name="consent">The player's decision.</param>
        public void SetConsent(AnalyticsConsent consent)
        {
            if (consent != AnalyticsConsent.Accepted && consent != AnalyticsConsent.Declined)
            {
                consent = AnalyticsConsent.Undecided;
            }

            Session? ended;
            Session? started = null;
            lock (_gate)
            {
                // Withdrawing still works while Dispose is flushing.
                if (consent == _consent || (_disposed && consent == AnalyticsConsent.Accepted))
                {
                    return;
                }
                _consent = consent;
                ended = EndSession();
                if (consent == AnalyticsConsent.Accepted && _transport != null)
                {
                    started = new Session(_gameVersion, _osFamily, _capacity);
                    _session = started;
                }
            }

            ended?.Cancel();
            if (started != null)
            {
                // "Unsafe" only means that the caller's execution context (async locals, the
                // current trace activity) does not flow into the worker, which is intended.
                ThreadPool.UnsafeQueueUserWorkItem(_ => { Task worker = RunAsync(started, _transport!); }, null);
            }
        }

        /// <summary>
        /// Records <c>level.start</c> and starts the level's timer for <see cref="LevelEnd"/>.
        /// Starting a level again restarts its timer. At most 64 levels are timed at once.
        /// </summary>
        /// <param name="level">The level's name, at most 64 bytes of UTF-8, for example <c>"1-1"</c>.</param>
        /// <param name="attempt">The attempt at this level, from 1. Lower values count as 1.</param>
        /// <param name="extraProps">
        /// Optional additional properties. Invalid ones, ones beyond the limit of 16 and ones named
        /// like a standard property are left out; the event is still recorded.
        /// </param>
        public void LevelStart(string level, int attempt = 1, AnalyticsProps? extraProps = null)
        {
            attempt = Math.Max(1, attempt);
            lock (_gate)
            {
                Session? session = ActiveSession;
                if (session is null || !IsLevelName(level))
                {
                    return;
                }
                var props = new SortedDictionary<string, PropValue>(StringComparer.Ordinal)
                {
                    [LevelProp] = PropValue.Of(level),
                    [AttemptProp] = PropValue.Of((double)attempt),
                };
                AddExtras(props, extraProps);
                session.Record("level.start", props);
                session.StartLevel(level, attempt);
            }
        }

        /// <summary>
        /// Records <c>level.end</c>. Values you leave out are filled in from the matching
        /// <see cref="LevelStart"/>: the same level and, if you pass one, the same attempt.
        /// Without a match they are not sent.
        /// </summary>
        /// <param name="level">The level's name, as passed to <see cref="LevelStart"/>.</param>
        /// <param name="outcome">How the attempt ended.</param>
        /// <param name="durationMs">
        /// How long the attempt took in milliseconds. Null or a negative value uses the timer,
        /// which includes pauses.
        /// </param>
        /// <param name="attempt">The attempt, from 1. Null or a lower value uses the started one.</param>
        /// <param name="extraProps">Optional additional properties, as for <see cref="LevelStart"/>.</param>
        public void LevelEnd(
            string level,
            LevelOutcome outcome,
            long? durationMs = null,
            int? attempt = null,
            AnalyticsProps? extraProps = null)
        {
            durationMs = durationMs < 0 ? null : durationMs;
            attempt = attempt < 1 ? null : attempt;
            string? outcomeName = OutcomeName(outcome);
            lock (_gate)
            {
                Session? session = ActiveSession;
                if (session is null || outcomeName is null || !IsLevelName(level))
                {
                    return;
                }
                if (session.TryEndLevel(level, attempt, out long measuredMs, out int startedAttempt))
                {
                    durationMs ??= measuredMs;
                    attempt ??= startedAttempt;
                }
                var props = new SortedDictionary<string, PropValue>(StringComparer.Ordinal)
                {
                    [LevelProp] = PropValue.Of(level),
                    [OutcomeProp] = PropValue.Of(outcomeName),
                };
                if (durationMs is long duration)
                {
                    props[DurationProp] = PropValue.Of((double)duration);
                }
                if (attempt is int number)
                {
                    props[AttemptProp] = PropValue.Of((double)number);
                }
                AddExtras(props, extraProps);
                session.Record("level.end", props);
            }
        }

        /// <summary>
        /// Records a custom event. An event that breaks a rule, here or in
        /// <see cref="AnalyticsProps"/>, is ignored as a whole.
        /// </summary>
        /// <param name="eventName">
        /// The event's name: 1 to 64 characters from <c>a-z 0-9 . _ -</c>, starting with a letter
        /// or digit, for example <c>"shop.buy"</c>.
        /// </param>
        /// <param name="props">Optional properties. They are copied.</param>
        public void Track(string eventName, AnalyticsProps? props = null)
        {
            if (eventName is null)
            {
                return;
            }
            lock (_gate)
            {
                ActiveSession?.Record(eventName, props?.Snapshot());
            }
        }

        /// <summary>
        /// Sends the queued events now and waits until they were sent or dropped, or until the
        /// timeout. Never throws. Not needed in normal operation.
        /// </summary>
        /// <param name="timeout">
        /// How long to wait: 2 seconds by default, at most 1 minute. Zero or less only triggers
        /// the sending.
        /// </param>
        public void Flush(TimeSpan? timeout = null)
        {
            lock (_gate)
            {
                Session? session = ActiveSession;
                if (session != null)
                {
                    SendAndWait(session, Clamp(timeout ?? DefaultFlushTimeout, TimeSpan.Zero, MaxFlushTimeout));
                }
            }
        }

        /// <summary>
        /// Ends the session: records <c>session.end</c>, sends what is queued for at most about 2
        /// seconds and releases all resources. Call it when the game shuts down. Never throws, and
        /// later calls on the client have no effect.
        /// </summary>
        public void Dispose()
        {
            Session? ended = null;
            lock (_gate)
            {
                if (_disposed)
                {
                    return;
                }
                Session? session = ActiveSession;
                _disposed = true;
                if (session != null)
                {
                    session.Record("session.end", new SortedDictionary<string, PropValue>(StringComparer.Ordinal)
                    {
                        [DurationProp] = PropValue.Of((double)session.ElapsedMs),
                    });
                    SendAndWait(session, DefaultFlushTimeout);
                    ended = EndSession();
                }
            }
            ended?.Cancel();
            _transport?.Dispose();
        }

        private Session? ActiveSession => _disposed ? null : _session;

        /// <summary>Forgets the session, if any, and wakes waiting callers. Requires the lock.</summary>
        private Session? EndSession()
        {
            Session? session = _session;
            session?.Forget();
            _session = null;
            Monitor.PulseAll(_gate);
            return session;
        }

        /// <summary>
        /// Triggers a send and waits until all events recorded so far have settled, the session
        /// ended or the timeout passed. Requires the lock, which is released while waiting.
        /// </summary>
        private void SendAndWait(Session session, TimeSpan timeout)
        {
            session.RequestSend();
            int target = session.LastSeq;
            var waited = Stopwatch.StartNew();
            while (_session == session && session.SettledSeq < target)
            {
                TimeSpan left = timeout - waited.Elapsed;
                if (left <= TimeSpan.Zero)
                {
                    return;
                }
                try
                {
                    Monitor.Wait(_gate, left);
                }
                catch (Exception e) when (e is PlatformNotSupportedException || e is ThreadInterruptedException)
                {
                    return; // single-threaded WebAssembly cannot wait; an interrupted thread should not
                }
            }
        }

        /// <summary>The background worker of one session: heartbeats and sending.</summary>
        private async Task RunAsync(Session session, Transport transport)
        {
            try
            {
                TimeSpan nextFlush = _flushInterval;
                TimeSpan nextHeartbeat = _heartbeatInterval;
                bool sending = false;
                while (true)
                {
                    TimeSpan now;
                    OutgoingBatch? batch = null;
                    lock (_gate)
                    {
                        if (_session != session)
                        {
                            return;
                        }
                        now = session.Elapsed;
                        if (now >= nextHeartbeat)
                        {
                            ActiveSession?.Record("session.heartbeat", null); // not after session.end
                            nextHeartbeat = now + _heartbeatInterval;
                        }
                        if (now >= nextFlush)
                        {
                            sending = true;
                            nextFlush = now + _flushInterval;
                        }
                        if (sending)
                        {
                            batch = session.TakeBatch();
                        }
                    }

                    if (batch is null)
                    {
                        TimeSpan next = nextFlush < nextHeartbeat ? nextFlush : nextHeartbeat;
                        sending = await session.WaitForSendRequest(next - now).ConfigureAwait(false);
                        continue;
                    }

                    bool keyAccepted = await transport.PostAsync(batch.Body, session.Ended).ConfigureAwait(false);
                    lock (_gate)
                    {
                        if (_session != session)
                        {
                            return;
                        }
                        session.SettledSeq = batch.LastSeq;
                        Monitor.PulseAll(_gate);
                        if (!keyAccepted)
                        {
                            EndSession();
                        }
                    }
                }
            }
            catch (OperationCanceledException)
            {
                // The session ended while the worker was waiting.
            }
        }

        private static bool IsLevelName(string? level) => WireRules.CheckPropValue(PropValue.Of(level)) is null;

        private static bool IsReservedLevelProp(string key) =>
            key == "level" || key == "attempt" || key == "outcome" || key == "duration_ms";

        /// <summary>Adds the valid non-reserved extras that fit; standard level properties are never filled from extras.</summary>
        private static void AddExtras(SortedDictionary<string, PropValue> props, AnalyticsProps? extras)
        {
            if (extras is null)
            {
                return;
            }
            foreach (var extra in extras.Snapshot())
            {
                if (props.Count < WireRules.MaxPropsPerEvent
                    && !IsReservedLevelProp(extra.Key)
                    && !props.ContainsKey(extra.Key)
                    && WireRules.CheckPropKey(extra.Key) is null
                    && WireRules.CheckPropValue(extra.Value) is null)
                {
                    props.Add(extra.Key, extra.Value);
                }
            }
        }

        private static string? OutcomeName(LevelOutcome outcome)
        {
            switch (outcome)
            {
                case LevelOutcome.Pass:
                    return "pass";
                case LevelOutcome.Fail:
                    return "fail";
                case LevelOutcome.Abandon:
                    return "abandon";
                default:
                    return null;
            }
        }

        private static string OsFamilyName(OsFamily family)
        {
            switch (family)
            {
                case OsFamily.Auto:
                    return DetectOsFamily();
                case OsFamily.Windows:
                    return "windows";
                case OsFamily.Linux:
                    return "linux";
                case OsFamily.MacOS:
                    return "macos";
                case OsFamily.Android:
                    return "android";
                case OsFamily.IOS:
                    return "ios";
                case OsFamily.Web:
                    return "web";
                default:
                    return "other";
            }
        }

        private static string DetectOsFamily()
        {
            // Specific platforms first: Mac Catalyst also reports itself as iOS.
            return Is("WINDOWS") ? "windows"
                : Is("ANDROID") ? "android"
                : Is("LINUX") ? "linux"
                : Is("OSX") || Is("MACCATALYST") ? "macos"
                : Is("IOS") ? "ios"
                : Is("BROWSER") ? "web"
                : "other";

            static bool Is(string platform) => RuntimeInformation.IsOSPlatform(OSPlatform.Create(platform));
        }

        private static TimeSpan Clamp(TimeSpan value, TimeSpan min, TimeSpan max) =>
            value < min ? min : value > max ? max : value;
    }
}
