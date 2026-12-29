using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Security.Cryptography;
using System.Threading;
using System.Threading.Tasks;
using ZeroAggro.Analytics.Wire;

namespace ZeroAggro.Analytics
{
    /// <summary>
    /// Everything that exists only while the player consents: the random session ID, the clock,
    /// the queue and the level timers. Dropping the instance forgets the session. Not
    /// thread-safe: <see cref="AnalyticsClient"/> guards it, except for the wait and cancel members.
    /// </summary>
    internal sealed class Session
    {
        private const int MaxOpenLevels = 64;

        private readonly byte[] _prefix;
        private readonly int _capacity;
        private readonly Stopwatch _clock = Stopwatch.StartNew();
        private readonly Queue<QueuedEvent> _queue = new Queue<QueuedEvent>();
        private readonly Dictionary<string, OpenLevel> _levels = new Dictionary<string, OpenLevel>(StringComparer.Ordinal);
        private readonly SemaphoreSlim _sendRequested = new SemaphoreSlim(0);

        // Neither has a timer or a wait handle, so there is nothing to dispose.
        private readonly CancellationTokenSource _ended = new CancellationTokenSource();

        public Session(string gameVersion, string osFamily, int capacity)
        {
            _prefix = BatchCodec.EncodePrefix(NewSessionId(), gameVersion, osFamily);
            _capacity = capacity;
            Record("session.start", 0, null);
        }

        public TimeSpan Elapsed => _clock.Elapsed;

        /// <summary>Capped at the contract's 7 days, so a longer session keeps sending valid events.</summary>
        public long ElapsedMs => Math.Min(_clock.ElapsedMilliseconds, WireRules.MaxElapsedMs);

        /// <summary>The seq of the newest recorded event.</summary>
        public int LastSeq { get; private set; }

        /// <summary>Every event up to this seq was sent or dropped.</summary>
        public int SettledSeq { get; set; }

        public CancellationToken Ended => _ended.Token;

        /// <summary>Queues an event if it is valid; an invalid one is ignored and uses no seq.</summary>
        public void Record(string name, SortedDictionary<string, PropValue>? props) => Record(name, ElapsedMs, props);

        /// <summary>Removes the next batch from the queue, or returns null when it is empty.</summary>
        public OutgoingBatch? TakeBatch()
        {
            var events = new List<byte[]>();
            int size = BatchCodec.SizeOfEmpty(_prefix);
            int lastSeq = 0;
            while (_queue.Count > 0 && events.Count < WireRules.MaxEventsPerBatch)
            {
                QueuedEvent next = _queue.Peek();
                int added = BatchCodec.SizeOfNext(events.Count, next.Json);
                if (size + added > WireRules.MaxBatchBytes)
                {
                    break;
                }
                _queue.Dequeue();
                events.Add(next.Json);
                size += added;
                lastSeq = next.Seq;
            }
            return events.Count == 0 ? null : new OutgoingBatch(BatchCodec.Assemble(_prefix, events, size), lastSeq);
        }

        /// <summary>Starts a level's timer. The number of open levels is bounded: the oldest is forgotten.</summary>
        public void StartLevel(string level, int attempt)
        {
            if (!_levels.ContainsKey(level) && _levels.Count >= MaxOpenLevels)
            {
                string? oldest = null;
                foreach (var open in _levels)
                {
                    if (oldest is null || open.Value.Seq < _levels[oldest].Seq)
                    {
                        oldest = open.Key;
                    }
                }
                _levels.Remove(oldest!);
            }
            _levels[level] = new OpenLevel(LastSeq, _clock.ElapsedMilliseconds, attempt);
        }

        /// <summary>
        /// Stops a level's timer. Fails if the level was not started, or if another attempt than
        /// the given one was.
        /// </summary>
        public bool TryEndLevel(string level, int? attempt, out long durationMs, out int startedAttempt)
        {
            durationMs = 0;
            startedAttempt = 0;
            if (!_levels.TryGetValue(level, out OpenLevel open) || (attempt ?? open.Attempt) != open.Attempt)
            {
                return false;
            }
            _levels.Remove(level);
            durationMs = _clock.ElapsedMilliseconds - open.StartedMs;
            startedAttempt = open.Attempt;
            return true;
        }

        public void Forget()
        {
            _queue.Clear();
            _levels.Clear();
        }

        public void RequestSend()
        {
            if (_sendRequested.CurrentCount == 0)
            {
                _sendRequested.Release();
            }
        }

        /// <summary>Waits for <see cref="RequestSend"/>; false after the timeout. Call without the lock.</summary>
        public Task<bool> WaitForSendRequest(TimeSpan timeout) =>
            _sendRequested.WaitAsync(timeout, _ended.Token);

        /// <summary>Aborts the request in flight and the wait above. Call without the lock.</summary>
        public void Cancel()
        {
            try
            {
                _ended.Cancel();
            }
            catch (AggregateException)
            {
                // A custom HTTP handler's cancellation callback failed. The session is over anyway.
            }
        }

        private void Record(string name, long elapsedMs, SortedDictionary<string, PropValue>? props)
        {
            if (LastSeq == int.MaxValue)
            {
                return;
            }
            var e = new WireEvent(LastSeq + 1, name, elapsedMs, props);
            if (WireRules.CheckEvent(e) != null)
            {
                return;
            }
            LastSeq = e.Seq;
            if (_queue.Count >= _capacity)
            {
                _queue.Dequeue();
            }
            _queue.Enqueue(new QueuedEvent(e.Seq, BatchCodec.EncodeEvent(e)));
            if (_queue.Count >= Math.Min(_capacity, WireRules.MaxEventsPerBatch))
            {
                RequestSend();
            }
        }

        /// <summary>A random UUID version 4 from the system's cryptographic generator.</summary>
        private static string NewSessionId()
        {
            var bytes = new byte[16];
            using (RandomNumberGenerator random = RandomNumberGenerator.Create())
            {
                random.GetBytes(bytes);
            }
            bytes[6] = (byte)((bytes[6] & 0x0f) | 0x40); // version 4
            bytes[8] = (byte)((bytes[8] & 0x3f) | 0x80); // RFC 4122 variant
            string hex = BitConverter.ToString(bytes).Replace("-", "").ToLowerInvariant();
            return hex.Substring(0, 8) + "-" + hex.Substring(8, 4) + "-" + hex.Substring(12, 4) + "-"
                + hex.Substring(16, 4) + "-" + hex.Substring(20);
        }

        private readonly struct QueuedEvent
        {
            public QueuedEvent(int seq, byte[] json)
            {
                Seq = seq;
                Json = json;
            }

            public int Seq { get; }

            public byte[] Json { get; }
        }

        private readonly struct OpenLevel
        {
            public OpenLevel(int seq, long startedMs, int attempt)
            {
                Seq = seq;
                StartedMs = startedMs;
                Attempt = attempt;
            }

            public int Seq { get; }

            public long StartedMs { get; }

            public int Attempt { get; }
        }
    }

    /// <summary>One encoded request body and the seq of its last event.</summary>
    internal sealed class OutgoingBatch
    {
        public OutgoingBatch(byte[] body, int lastSeq)
        {
            Body = body;
            LastSeq = lastSeq;
        }

        public byte[] Body { get; }

        public int LastSeq { get; }
    }
}
