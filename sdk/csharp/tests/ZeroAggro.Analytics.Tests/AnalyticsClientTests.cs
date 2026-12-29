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
    public class AnalyticsClientTests
    {
        private static readonly TimeSpan Long = TimeSpan.FromSeconds(20);

        private readonly FakeServer _server = new();

        // Consent

        [Theory]
        [InlineData(AnalyticsConsent.Undecided)]
        [InlineData(AnalyticsConsent.Declined)]
        public void Nothing_is_sent_without_consent(AnalyticsConsent consent)
        {
            using (AnalyticsClient client = _server.CreateClient())
            {
                client.SetConsent(consent);
                client.Track("shop.buy");
                client.LevelStart("1-1");
                client.LevelEnd("1-1", LevelOutcome.Pass);
                client.Flush();
                Assert.Equal(consent, client.Consent);
            }

            Assert.Equal(0, _server.Requests);
        }

        [Fact]
        public void Events_from_before_consent_are_never_sent()
        {
            using AnalyticsClient client = _server.CreateClient();
            client.Track("early");
            client.SetConsent(AnalyticsConsent.Accepted);
            client.Flush(Long);

            Assert.Equal(new[] { "session.start" }, _server.Names);
        }

        [Fact]
        public void Accepting_starts_a_session()
        {
            using AnalyticsClient client = _server.CreateAcceptedClient(o => o.OsFamily = OsFamily.IOS);
            client.Flush(Long);

            Batch batch = Assert.Single(_server.Batches);
            WireEvent start = Assert.Single(batch.Events);
            Assert.Equal(AnalyticsConsent.Accepted, client.Consent);
            Assert.Equal("1.0", batch.GameVersion);
            Assert.Equal("ios", batch.OsFamily);
            Assert.Equal(("session.start", 1, 0L), (start.Name, start.Seq, start.ElapsedMs));
            Assert.Null(start.Props);
        }

        [Fact]
        public void Accepting_twice_keeps_the_session()
        {
            using AnalyticsClient client = _server.CreateAcceptedClient();
            client.SetConsent(AnalyticsConsent.Accepted);
            client.Track("a");
            client.Flush(Long);

            Assert.Equal(new[] { "session.start", "a" }, _server.Names);
        }

        [Theory]
        [InlineData(AnalyticsConsent.Declined)]
        [InlineData(AnalyticsConsent.Undecided)]
        public void Withdrawing_forgets_queued_events_and_a_new_consent_is_a_new_session(AnalyticsConsent withdrawn)
        {
            using AnalyticsClient client = _server.CreateAcceptedClient();
            client.Flush(Long);
            client.LevelStart("1-1", 3);
            client.Track("unsent");
            client.SetConsent(withdrawn);
            client.Track("ignored");
            client.Flush(Long);
            Assert.Equal(1, _server.Requests);

            client.SetConsent(AnalyticsConsent.Accepted);
            client.LevelEnd("1-1", LevelOutcome.Pass);
            client.Flush(Long);

            Batch second = _server.Batches[1];
            Assert.NotEqual(_server.Batches[0].SessionId, second.SessionId);
            Assert.Equal(new[] { 1, 2 }, second.Events.Select(e => e.Seq));
            Assert.Equal(new[] { "session.start", "level.end" }, second.Events.Select(e => e.Name));
            Assert.Equal(new[] { "level", "outcome" }, second.Events[1].Props!.Keys);
        }

        [Fact]
        public void Withdrawing_aborts_the_request_in_flight()
        {
            using var aborted = new ManualResetEventSlim();
            _server.Respond = async (_, cancelled) =>
            {
                using (cancelled.Register(aborted.Set))
                {
                    await Task.Delay(Timeout.Infinite, cancelled);
                }
                return HttpStatusCode.NoContent;
            };
            using AnalyticsClient client = _server.CreateAcceptedClient();
            client.Flush(TimeSpan.Zero);
            FakeServer.WaitUntil(() => _server.Requests == 1);

            client.SetConsent(AnalyticsConsent.Declined);

            Assert.True(aborted.Wait(Long));
        }

        [Fact]
        public void An_undefined_consent_value_counts_as_undecided()
        {
            using AnalyticsClient client = _server.CreateAcceptedClient();
            client.SetConsent((AnalyticsConsent)99);
            client.Flush();

            Assert.Equal(AnalyticsConsent.Undecided, client.Consent);
            Assert.Equal(0, _server.Requests);
        }

        // Settings

        [Theory]
        [InlineData("nope", "1.0", "https://example.test/")]
        [InlineData(null, "1.0", "https://example.test/")]
        [InlineData(FakeServer.Key, " 1.0", "https://example.test/")]
        [InlineData(FakeServer.Key, "123456789012345678901234567890123", "https://example.test/")]
        [InlineData(FakeServer.Key, "1.0", "/relative")]
        [InlineData(FakeServer.Key, "1.0", "ftp://example.test/")]
        [InlineData(FakeServer.Key, "1.0", "")]
        [InlineData(FakeServer.Key, "1.0", null)]
        public void Malformed_settings_disable_the_client(string? key, string version, string? endpoint)
        {
            using (AnalyticsClient client = _server.CreateClient(o => o.Endpoint = endpoint!, key!, version))
            {
                client.SetConsent(AnalyticsConsent.Accepted);
                client.Track("a");
                client.LevelStart("1-1");
                client.Flush();
                Assert.Equal(AnalyticsConsent.Accepted, client.Consent);
            }

            Assert.Equal(0, _server.Requests);
        }

        [Fact]
        public void Numeric_settings_out_of_range_are_tolerated()
        {
            using AnalyticsClient client = _server.CreateAcceptedClient(o =>
            {
                o.FlushInterval = TimeSpan.MaxValue;
                o.HeartbeatInterval = TimeSpan.MaxValue;
                o.RequestTimeout = TimeSpan.MaxValue;
                o.MaxQueueCapacity = -1;
            });
            client.Flush(Long);

            Assert.Equal(new[] { "session.start" }, _server.Names);
        }

        [Fact]
        public void Options_have_the_documented_defaults()
        {
            var options = new AnalyticsOptions(FakeServer.Key);

            Assert.Equal(FakeServer.Key, options.PublicKey);
            Assert.Equal("", options.GameVersion);
            Assert.Equal("https://in.zeroaggro.com/api/v1/analytics/ingest", options.Endpoint);
            Assert.Equal(OsFamily.Auto, options.OsFamily);
            Assert.Equal(TimeSpan.FromSeconds(30), options.FlushInterval);
            Assert.Equal(TimeSpan.FromSeconds(60), options.HeartbeatInterval);
            Assert.Equal(TimeSpan.FromSeconds(10), options.RequestTimeout);
            Assert.Equal(256, options.MaxQueueCapacity);
            Assert.Null(options.HttpMessageHandler);
        }

        [Fact]
        public void The_operating_system_is_detected()
        {
            using AnalyticsClient client = _server.CreateAcceptedClient();
            client.Flush(Long);

            string expected = OperatingSystem.IsWindows() ? "windows" : OperatingSystem.IsMacOS() ? "macos" : "linux";
            Assert.Equal(expected, _server.Batches[0].OsFamily);
        }

        // Events

        [Fact]
        public void Props_are_copied_when_the_event_is_recorded()
        {
            using AnalyticsClient client = _server.CreateAcceptedClient();
            AnalyticsProps props = new AnalyticsProps()
                .Add("text", "schön 😀").Add("real", 0.5).Add("long", 5_000_000_000L).Add("int", 1).Add("flag", true);
            client.Track("a", props);
            client.Track("b", props.Add("int", 2).Add("more", "x"));
            client.Flush(Long);

            SortedDictionary<string, PropValue> a = _server.Events[1].Props!;
            Assert.Equal(new[] { "flag", "int", "long", "real", "text" }, a.Keys);
            Assert.Equal("schön 😀", a["text"].Text);
            Assert.Equal((0.5, 5e9, 1.0, true), (a["real"].Number, a["long"].Number, a["int"].Number, a["flag"].Flag));
            Assert.Equal((6, 2.0), (_server.Events[2].Props!.Count, _server.Events[2].Props!["int"].Number));
        }

        [Fact]
        public void Invalid_events_are_ignored_and_use_no_seq()
        {
            var tooMany = new AnalyticsProps();
            for (int i = 0; i < 17; i++)
            {
                tooMany.Add("k" + i, i);
            }
            using AnalyticsClient client = _server.CreateAcceptedClient();
            client.Track(null!);
            client.Track("");
            client.Track("Upper");
            client.Track("a", tooMany);
            client.Track("a", new AnalyticsProps().Add("k", double.NaN));
            client.Track("a", new AnalyticsProps().Add("k", new string('ä', 33)));
            client.Track("a", new AnalyticsProps().Add("k", "lone \ud800"));
            client.Track("a", new AnalyticsProps().Add("k", null!));
            client.Track("a", new AnalyticsProps().Add(null!, 1));
            client.Track("valid");
            client.Flush(Long);

            Assert.Equal(new[] { "session.start", "valid" }, _server.Names);
            Assert.Equal(2, _server.Events[1].Seq);
        }

        [Fact]
        public void Level_end_uses_the_started_timer_and_attempt()
        {
            using AnalyticsClient client = _server.CreateAcceptedClient();
            client.LevelStart("1-1 Tutorial", 3, new AnalyticsProps().Add("mode", "hard"));
            Thread.Sleep(60);
            client.LevelEnd("1-1 Tutorial", LevelOutcome.Fail);
            client.LevelEnd("1-1 Tutorial", LevelOutcome.Abandon);
            client.Flush(Long);

            SortedDictionary<string, PropValue> start = _server.Events[1].Props!;
            SortedDictionary<string, PropValue> end = _server.Events[2].Props!;
            Assert.Equal(("level.start", "1-1 Tutorial", 3.0, "hard"),
                (_server.Events[1].Name, start["level"].Text, start["attempt"].Number, start["mode"].Text));
            Assert.Equal(("level.end", "1-1 Tutorial", 3.0, "fail"),
                (_server.Events[2].Name, end["level"].Text, end["attempt"].Number, end["outcome"].Text));
            Assert.InRange(end["duration_ms"].Number, 50, 20_000);
            Assert.Equal(new[] { "level", "outcome" }, _server.Events[3].Props!.Keys);
            Assert.Equal("abandon", _server.Events[3].Props!["outcome"].Text);
        }

        [Fact]
        public void Level_end_prefers_explicit_values()
        {
            using AnalyticsClient client = _server.CreateAcceptedClient();
            client.LevelStart("a", 1);
            client.LevelEnd("a", LevelOutcome.Pass, durationMs: 64200, attempt: 1);
            client.LevelStart("b", 1);
            client.LevelEnd("b", LevelOutcome.Pass, attempt: 2); // not the started attempt
            client.LevelEnd("b", LevelOutcome.Pass, durationMs: -1, attempt: 0); // same as omitted
            client.Flush(Long);

            Assert.Equal(64200, _server.Events[2].Props!["duration_ms"].Number);
            Assert.Equal(new[] { "attempt", "level", "outcome" }, _server.Events[4].Props!.Keys);
            Assert.Equal(new[] { "attempt", "duration_ms", "level", "outcome" }, _server.Events[5].Props!.Keys);
            Assert.Equal(1, _server.Events[5].Props!["attempt"].Number);
        }

        [Fact]
        public void Level_extras_never_displace_the_standard_props()
        {
            AnalyticsProps extras = new AnalyticsProps()
                .Add("level", "fake")
                .Add("attempt", -5)
                .Add("duration_ms", "fake")
                .Add("outcome", "fake")
                .Add("BAD", 1)
                .Add("nan", double.NaN);
            for (int i = 10; i < 30; i++)
            {
                extras.Add("k" + i, i);
            }
            using AnalyticsClient client = _server.CreateAcceptedClient();
            client.LevelStart("1-1", 0, extras);
            client.LevelEnd("1-1", LevelOutcome.Pass, extraProps: extras);
            client.LevelEnd("unstarted", LevelOutcome.Fail, extraProps: extras);
            client.LevelStart(new string('x', 65));
            client.LevelStart(null!);
            client.LevelEnd(null!, LevelOutcome.Pass);
            client.LevelEnd("1-1", (LevelOutcome)99);
            client.Flush(Long);

            Assert.Equal(4, _server.Events.Count);

            // LevelStart never receives duration_ms or outcome from extras.
            var startProps = _server.Events[1].Props!;
            Assert.Equal(16, startProps.Count);
            Assert.Equal(("1-1", 1.0), (startProps["level"].Text, startProps["attempt"].Number));
            Assert.DoesNotContain("duration_ms", startProps.Keys);
            Assert.DoesNotContain("outcome", startProps.Keys);

            // Matched LevelEnd keeps its real level/attempt/duration_ms/outcome.
            var endProps = _server.Events[2].Props!;
            Assert.Equal(16, endProps.Count);
            Assert.Equal(("1-1", 1.0, "pass"), (endProps["level"].Text, endProps["attempt"].Number, endProps["outcome"].Text));
            Assert.True(endProps["duration_ms"].Kind == ZeroAggro.Analytics.Wire.PropKind.Number);

            // Unmatched LevelEnd never lets extras inject attempt or duration_ms.
            var unmatchedProps = _server.Events[3].Props!;
            Assert.Equal(16, unmatchedProps.Count);
            Assert.Equal(("unstarted", "fail"), (unmatchedProps["level"].Text, unmatchedProps["outcome"].Text));
            Assert.DoesNotContain("attempt", unmatchedProps.Keys);
            Assert.DoesNotContain("duration_ms", unmatchedProps.Keys);
        }

        [Fact]
        public void Open_levels_are_bounded_and_the_oldest_is_forgotten()
        {
            using AnalyticsClient client = _server.CreateAcceptedClient();
            for (int i = 0; i < 65; i++)
            {
                client.LevelStart("level " + i);
            }
            client.LevelEnd("level 0", LevelOutcome.Pass);
            client.LevelEnd("level 1", LevelOutcome.Pass);
            client.Flush(Long);

            WireEvent[] ends = _server.Events.Where(e => e.Name == "level.end").ToArray();
            Assert.False(ends[0].Props!.ContainsKey("duration_ms"));
            Assert.True(ends[1].Props!.ContainsKey("duration_ms"));
        }

        // Batching and background work

        [Fact]
        public void Batches_respect_the_event_limit()
        {
            using AnalyticsClient client = _server.CreateAcceptedClient();
            for (int i = 0; i < 119; i++)
            {
                client.Track("tick");
            }
            client.Flush(Long);

            Assert.Equal(Enumerable.Range(1, 120), _server.Events.Select(e => e.Seq));
            Assert.All(_server.Batches, b => Assert.InRange(b.Events.Count, 1, 50));
        }

        [Fact]
        public void Batches_respect_the_size_limit()
        {
            var props = new AnalyticsProps();
            for (int i = 10; i < 26; i++)
            {
                props.Add("k" + i, new string('"', 64)); // 128 bytes once escaped
            }
            using AnalyticsClient client = _server.CreateAcceptedClient();
            for (int i = 0; i < 60; i++)
            {
                client.Track("big", props);
            }
            client.Flush(Long);

            // The fake server rejects any body over 65536 bytes.
            Assert.Equal(Enumerable.Range(1, 61), _server.Events.Select(e => e.Seq));
            Assert.True(_server.Batches.Count >= 3);
        }

        [Fact]
        public void A_full_queue_drops_the_oldest_events_and_keeps_seq_increasing()
        {
            var release = new TaskCompletionSource<HttpStatusCode>(TaskCreationOptions.RunContinuationsAsynchronously);
            _server.Respond = (_, _) => release.Task;
            using AnalyticsClient client = _server.CreateAcceptedClient(o => o.MaxQueueCapacity = 5);
            client.Flush(TimeSpan.Zero);
            FakeServer.WaitUntil(() => _server.Requests == 1);
            for (int i = 0; i < 20; i++)
            {
                client.Track("tick"); // seq 2..21
            }
            release.SetResult(HttpStatusCode.NoContent);
            client.Flush(Long);

            Assert.Equal(new[] { 1, 17, 18, 19, 20, 21 }, _server.Events.Select(e => e.Seq));
        }

        [Fact]
        public void Events_are_flushed_and_heartbeats_recorded_in_the_background()
        {
            using AnalyticsClient client = _server.CreateAcceptedClient(o =>
            {
                o.FlushInterval = TimeSpan.FromMilliseconds(100);
                o.HeartbeatInterval = TimeSpan.FromMilliseconds(100);
            });

            FakeServer.WaitUntil(() => _server.Names.Count(n => n == "session.heartbeat") >= 2);
            WireEvent beat = _server.Events.First(e => e.Name == "session.heartbeat");
            Assert.InRange(beat.ElapsedMs, 90, 20_000);
        }

        [Fact]
        public void A_full_batch_is_sent_before_the_flush_interval()
        {
            using AnalyticsClient client = _server.CreateAcceptedClient();
            for (int i = 0; i < 49; i++)
            {
                client.Track("tick");
            }

            FakeServer.WaitUntil(() => _server.Events.Count == 50);
        }

        [Fact]
        public async Task Concurrent_calls_lose_nothing_and_keep_order()
        {
            using AnalyticsClient client = _server.CreateAcceptedClient(o => o.MaxQueueCapacity = 10_000);
            var shared = new AnalyticsProps();
            await Task.WhenAll(Enumerable.Range(0, 8).Select(worker => Task.Run(() =>
            {
                for (int i = 0; i < 250; i++)
                {
                    client.Track("tick", shared.Add("w" + worker, i));
                    if (i % 100 == 0)
                    {
                        client.Flush(TimeSpan.FromMilliseconds(5));
                    }
                }
            })));
            client.Flush(Long);

            Assert.Equal(Enumerable.Range(1, 2001), _server.Events.Select(e => e.Seq));
            Assert.Single(_server.Batches.Select(b => b.SessionId).Distinct());
            long[] elapsed = _server.Events.Select(e => e.ElapsedMs).ToArray();
            Assert.Equal(elapsed.Order(), elapsed);
        }

        [Fact]
        public async Task Concurrent_consent_changes_never_mix_sessions()
        {
            AnalyticsClient client = _server.CreateClient();
            Task tracking = Task.Run(() =>
            {
                for (int i = 0; i < 5_000; i++)
                {
                    client.Track("tick");
                }
            });
            for (int i = 0; i < 200; i++)
            {
                client.SetConsent(i % 2 == 0 ? AnalyticsConsent.Accepted : AnalyticsConsent.Declined);
                client.Flush(TimeSpan.Zero);
            }
            await tracking;
            client.Dispose();

            foreach (var session in _server.Batches.GroupBy(b => b.SessionId))
            {
                int[] seqs = session.SelectMany(b => b.Events).Select(e => e.Seq).ToArray();
                Assert.Equal(seqs.Order().Distinct(), seqs);
            }
        }

        // Server answers

        [Theory]
        [InlineData(HttpStatusCode.OK)]
        [InlineData(HttpStatusCode.Redirect)]
        [InlineData(HttpStatusCode.BadRequest)]
        [InlineData(HttpStatusCode.RequestEntityTooLarge)]
        [InlineData(HttpStatusCode.UnsupportedMediaType)]
        [InlineData(HttpStatusCode.TooManyRequests)]
        [InlineData(HttpStatusCode.InternalServerError)]
        [InlineData(HttpStatusCode.ServiceUnavailable)]
        public void Any_answer_but_401_settles_the_batch_without_a_retry(HttpStatusCode status)
        {
            _server.Respond = (number, _) => Task.FromResult(number == 1 ? status : HttpStatusCode.NoContent);
            using AnalyticsClient client = _server.CreateAcceptedClient();
            client.Flush(Long);
            client.Track("next");
            client.Flush(Long);

            Assert.Equal(new[] { 1, 2 }, _server.Batches.Select(b => b.Events.Single().Seq));
        }

        [Fact]
        public void A_401_stops_the_session_until_consent_is_renewed()
        {
            _server.Respond = (number, _) => Task.FromResult(number == 1 ? HttpStatusCode.Unauthorized : HttpStatusCode.NoContent);
            using AnalyticsClient client = _server.CreateAcceptedClient();
            for (int i = 0; i < 80; i++)
            {
                client.Track("tick");
            }
            client.Flush(Long);
            client.Track("ignored");
            client.Flush(Long);
            Assert.Equal(1, _server.Requests);
            Assert.Equal(AnalyticsConsent.Accepted, client.Consent);

            client.SetConsent(AnalyticsConsent.Declined);
            client.SetConsent(AnalyticsConsent.Accepted);
            client.Flush(Long);

            Assert.Equal(2, _server.Requests);
            Assert.NotEqual(_server.Batches[0].SessionId, _server.Batches[1].SessionId);
        }

        [Fact]
        public void Network_errors_drop_the_batch_and_the_client_carries_on()
        {
            _server.Respond = (number, _) => number switch
            {
                1 => Task.FromException<HttpStatusCode>(new HttpRequestException("offline")),
                2 => throw new InvalidOperationException("broken handler"),
                _ => Task.FromResult(HttpStatusCode.NoContent),
            };
            using AnalyticsClient client = _server.CreateAcceptedClient();
            client.Flush(Long);
            client.Track("second");
            client.Flush(Long);
            client.Track("third");
            client.Flush(Long);

            Assert.Equal(new[] { 1, 2, 3 }, _server.Batches.Select(b => b.Events.Single().Seq));
        }

        [Fact]
        public void A_slow_request_times_out()
        {
            _server.Respond = async (number, cancelled) =>
            {
                await Task.Delay(number == 1 ? Timeout.Infinite : 0, cancelled);
                return HttpStatusCode.NoContent;
            };
            using AnalyticsClient client = _server.CreateAcceptedClient(o => o.RequestTimeout = TimeSpan.FromMilliseconds(100));
            client.Flush(Long);
            client.Track("next");
            client.Flush(Long);

            Assert.Equal(2, _server.Requests);
        }

        // Flush and Dispose

        [Fact]
        public void Dispose_ends_the_session_and_sends_everything()
        {
            AnalyticsClient client = _server.CreateAcceptedClient();
            client.Track("a");
            Thread.Sleep(30);
            client.Dispose();
            client.Dispose();
            client.Track("late");
            client.LevelStart("late");
            client.Flush();
            client.SetConsent(AnalyticsConsent.Declined);
            client.SetConsent(AnalyticsConsent.Accepted);
            client.Flush();

            Assert.Equal(new[] { "session.start", "a", "session.end" }, _server.Names);
            WireEvent end = _server.Events[2];
            Assert.InRange(end.Props!["duration_ms"].Number, 25, end.ElapsedMs);
            Assert.False(_server.Disposed); // the caller owns its handler
        }

        [Fact]
        public void Flush_and_Dispose_are_bounded_when_the_server_hangs()
        {
            _server.Respond = async (_, _) =>
            {
                await Task.Delay(Timeout.Infinite, CancellationToken.None); // ignores cancellation as well
                return HttpStatusCode.NoContent;
            };
            AnalyticsClient client = _server.CreateAcceptedClient();
            var waited = Stopwatch.StartNew();
            client.Flush(TimeSpan.FromMilliseconds(100));
            Assert.InRange(waited.Elapsed.TotalSeconds, 0.09, 1.5);

            waited.Restart();
            client.Dispose();
            Assert.InRange(waited.Elapsed.TotalSeconds, 1.5, 10);
        }

        [Fact]
        public async Task Consent_can_be_withdrawn_while_Dispose_is_flushing()
        {
            _server.Respond = async (_, cancelled) =>
            {
                await Task.Delay(Timeout.Infinite, cancelled);
                return HttpStatusCode.NoContent;
            };
            AnalyticsClient client = _server.CreateAcceptedClient();
            client.Flush(TimeSpan.Zero);
            FakeServer.WaitUntil(() => _server.Requests == 1);
            Task dispose = Task.Run(client.Dispose);
            await Task.Delay(50);
            client.SetConsent(AnalyticsConsent.Declined);

            await dispose.WaitAsync(Long);
            Assert.Equal(1, _server.Requests); // session.end was never sent
        }

        [Fact]
        public void A_missing_options_object_is_a_programming_error()
        {
            Assert.Throws<ArgumentNullException>(() => new AnalyticsClient(null!));
        }
    }
}
