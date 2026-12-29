using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Linq;
using System.Net;
using System.Net.Sockets;
using System.Text;
using System.Threading.Tasks;
using Xunit;

namespace ZeroAggro.Analytics.Tests
{
    /// <summary>The built-in HTTP stack over a real loopback socket.</summary>
    public class DefaultTransportTests
    {
        [Fact]
        public async Task A_request_carries_only_the_contracts_headers()
        {
            using var listener = new TcpListener(IPAddress.Loopback, 0);
            listener.Start();
            int port = ((IPEndPoint)listener.LocalEndpoint).Port;
            Task<string[]> request = AnswerWithCookieAndRedirectAsync(listener, port);

            using var trace = new Activity("game").SetIdFormat(ActivityIdFormat.W3C).Start(); // would add traceparent
            using (var client = new AnalyticsClient(new AnalyticsOptions(FakeServer.Key)
            {
                Endpoint = $"http://127.0.0.1:{port}/api/v1/analytics/ingest",
            }))
            {
                client.SetConsent(AnalyticsConsent.Accepted);
                client.Flush(TimeSpan.FromSeconds(20));
                Assert.False(listener.Pending(), "The redirect was followed.");
                client.SetConsent(AnalyticsConsent.Declined);
            }

            string[] lines = await request.WaitAsync(TimeSpan.FromSeconds(20));
            Assert.Equal("POST /api/v1/analytics/ingest HTTP/1.1", lines[0]);
            Assert.Equal(
                new[]
                {
                    "Authorization: Bearer " + FakeServer.Key,
                    "Content-Type: application/json",
                    $"Host: 127.0.0.1:{port}",
                },
                lines.Skip(1).Where(l => !l.StartsWith("Content-Length: ", StringComparison.Ordinal)).Order(StringComparer.Ordinal));
        }

        private static async Task<string[]> AnswerWithCookieAndRedirectAsync(TcpListener listener, int port)
        {
            using TcpClient connection = await listener.AcceptTcpClientAsync();
            NetworkStream stream = connection.GetStream();
            using var reader = new StreamReader(stream, Encoding.ASCII, false, 1024, leaveOpen: true);
            var lines = new List<string>();
            while (await reader.ReadLineAsync() is { Length: > 0 } line)
            {
                lines.Add(line);
            }
            byte[] answer = Encoding.ASCII.GetBytes(
                "HTTP/1.1 307 Temporary Redirect\r\nLocation: http://127.0.0.1:" + port + "/elsewhere\r\n"
                + "Set-Cookie: id=1\r\nContent-Length: 0\r\nConnection: close\r\n\r\n");
            await stream.WriteAsync(answer);
            return lines.ToArray();
        }
    }
}
