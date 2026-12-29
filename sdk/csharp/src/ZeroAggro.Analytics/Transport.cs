using System;
using System.Net;
using System.Net.Http;
using System.Net.Http.Headers;
using System.Threading;
using System.Threading.Tasks;

namespace ZeroAggro.Analytics
{
    /// <summary>Posts encoded batches. A batch is tried once: every failure drops it silently.</summary>
    internal sealed class Transport : IDisposable
    {
        private readonly HttpClient _http;
        private readonly Uri _endpoint;
        private readonly AuthenticationHeaderValue _authorization;
        private readonly TimeSpan _timeout;

        public Transport(Uri endpoint, string publicKey, TimeSpan timeout, HttpMessageHandler? handler)
        {
            _http = handler is null
                ? new HttpClient(CreateHandler(), disposeHandler: true)
                : new HttpClient(handler, disposeHandler: false);
            _http.Timeout = Timeout.InfiniteTimeSpan; // each request has its own timeout
            _endpoint = endpoint;
            _authorization = new AuthenticationHeaderValue("Bearer", publicKey);
            _timeout = timeout;
        }

        /// <summary>
        /// Sends one batch. Never throws. Returns false only when the server rejected the key
        /// (401), after which sending more is pointless.
        /// </summary>
        public async Task<bool> PostAsync(byte[] body, CancellationToken cancelled)
        {
            try
            {
                using (var timeout = CancellationTokenSource.CreateLinkedTokenSource(cancelled))
                using (var request = new HttpRequestMessage(HttpMethod.Post, _endpoint))
                {
                    timeout.CancelAfter(_timeout);
                    request.Headers.Authorization = _authorization;
                    request.Headers.ExpectContinue = false; // on by default on .NET Framework
                    request.Content = new ByteArrayContent(body);
                    request.Content.Headers.ContentType = new MediaTypeHeaderValue("application/json");
                    using (HttpResponseMessage response = await _http
                        .SendAsync(request, HttpCompletionOption.ResponseHeadersRead, timeout.Token)
                        .ConfigureAwait(false))
                    {
                        return response.StatusCode != HttpStatusCode.Unauthorized;
                    }
                }
            }
            catch (Exception)
            {
                // Offline, timed out, cancelled, or a custom handler failed: analytics must never
                // disturb the game, and the contract asks clients to drop rather than retry.
                return true;
            }
        }

        public void Dispose() => _http.Dispose();

        /// <summary>No cookies, no redirects and no trace headers: a request carries only the contract's headers.</summary>
        private static HttpMessageHandler CreateHandler()
        {
#if NET8_0_OR_GREATER
            if (SocketsHttpHandler.IsSupported)
            {
                return new SocketsHttpHandler
                {
                    UseCookies = false,
                    AllowAutoRedirect = false,
                    ActivityHeadersPropagator = null,
                };
            }
            return new HttpClientHandler(); // browsers: fetch() sends no cookies across origins
#else
            var handler = new HttpClientHandler();
            try { handler.UseCookies = false; } catch (PlatformNotSupportedException) { }
            try { handler.AllowAutoRedirect = false; } catch (PlatformNotSupportedException) { }
            return handler;
#endif
        }
    }
}
