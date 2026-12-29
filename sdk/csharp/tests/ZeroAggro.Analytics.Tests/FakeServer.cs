using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Linq;
using System.Net;
using System.Net.Http;
using System.Threading;
using System.Threading.Tasks;
using Xunit;
using ZeroAggro.Analytics.Wire;

namespace ZeroAggro.Analytics.Tests
{
    /// <summary>
    /// The ingest endpoint as an HTTP handler. Every body it receives must be a canonical batch
    /// that the strict parser accepts, so each client test also checks the wire format.
    /// </summary>
    internal sealed class FakeServer : HttpMessageHandler
    {
        public const string Key = "za_pub_0123456789abcdef0123456789abcdef";

        private readonly List<Batch> _batches = new();
        private readonly List<string> _problems = new();

        /// <summary>Answers a request; the number counts from 1.</summary>
        public Func<int, CancellationToken, Task<HttpStatusCode>> Respond { get; set; } =
            (_, _) => Task.FromResult(HttpStatusCode.NoContent);

        public bool Disposed { get; private set; }

        public int Requests { get; private set; }

        public IReadOnlyList<Batch> Batches
        {
            get
            {
                lock (_batches)
                {
                    Assert.Empty(_problems);
                    return _batches.ToArray();
                }
            }
        }

        public IReadOnlyList<WireEvent> Events => Batches.SelectMany(b => b.Events).ToArray();

        public IEnumerable<string> Names => Events.Select(e => e.Name);

        /// <summary>A client whose timers never fire during a test unless the test shortens them.</summary>
        public AnalyticsClient CreateClient(Action<AnalyticsOptions>? configure = null, string key = Key, string? version = "1.0")
        {
            var options = new AnalyticsOptions(key, version)
            {
                HttpMessageHandler = this,
                FlushInterval = TimeSpan.FromHours(1),
                HeartbeatInterval = TimeSpan.FromHours(1),
            };
            configure?.Invoke(options);
            return new AnalyticsClient(options);
        }

        public AnalyticsClient CreateAcceptedClient(Action<AnalyticsOptions>? configure = null)
        {
            AnalyticsClient client = CreateClient(configure);
            client.SetConsent(AnalyticsConsent.Accepted);
            return client;
        }

        public static void WaitUntil(Func<bool> condition)
        {
            var waited = Stopwatch.StartNew();
            while (!condition())
            {
                Assert.True(waited.Elapsed < TimeSpan.FromSeconds(20), "The condition was not met in time.");
                Thread.Sleep(5);
            }
        }

        protected override async Task<HttpResponseMessage> SendAsync(HttpRequestMessage request, CancellationToken cancellationToken)
        {
            byte[] body = await request.Content!.ReadAsByteArrayAsync(cancellationToken);
            int number;
            lock (_batches)
            {
                number = ++Requests;
                try
                {
                    Batch batch = BatchCodec.Parse(body);
                    if (!BatchCodec.Encode(batch).AsSpan().SequenceEqual(body))
                    {
                        _problems.Add("not canonical");
                    }
                    _batches.Add(batch);
                }
                catch (WireException e)
                {
                    _problems.Add(e.Message);
                }
            }
            return new HttpResponseMessage(await Respond(number, cancellationToken));
        }

        protected override void Dispose(bool disposing)
        {
            Disposed = true;
            base.Dispose(disposing);
        }
    }
}
