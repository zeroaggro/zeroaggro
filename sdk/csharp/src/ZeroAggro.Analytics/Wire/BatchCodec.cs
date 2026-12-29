using System;
using System.Collections.Generic;
using System.Text;

namespace ZeroAggro.Analytics.Wire
{
    /// <summary>
    /// Encodes and strictly parses request bodies of wire contract version 1. The golden fixtures
    /// in public/pkg/analytics/testdata pin both directions byte for byte.
    /// </summary>
    internal static class BatchCodec
    {
        private static readonly byte[] Suffix = { (byte)']', (byte)'}' };

        /// <summary>Validates a batch and returns its canonical bytes.</summary>
        /// <exception cref="WireException">The batch violates the contract or is too large.</exception>
        public static byte[] Encode(Batch batch)
        {
            WireError? error = WireRules.CheckBatch(batch);
            if (error != null)
            {
                throw new WireException(error);
            }
            byte[] prefix = EncodePrefix(batch.SessionId, batch.GameVersion, batch.OsFamily);
            var events = new List<byte[]>(batch.Events.Count);
            int size = SizeOfEmpty(prefix);
            foreach (WireEvent e in batch.Events)
            {
                byte[] encoded = EncodeEvent(e);
                size += SizeOfNext(events.Count, encoded);
                events.Add(encoded);
            }
            if (size > WireRules.MaxBatchBytes)
            {
                throw new WireException("", WireCode.TooLarge);
            }
            return Assemble(prefix, events, size);
        }

        /// <summary>Parses one request body.</summary>
        /// <exception cref="WireException">The body violates the contract.</exception>
        public static Batch Parse(byte[] body) => BatchParser.Parse(body);

        /// <summary>Encodes everything before the first event. The values must be valid.</summary>
        public static byte[] EncodePrefix(string sessionId, string gameVersion, string osFamily)
        {
            var json = new StringBuilder(160);
            json.Append("{\"v\":").Append(JsonNumber.Format(WireRules.SchemaVersion)).Append(",\"session_id\":");
            AppendString(json, sessionId);
            json.Append(",\"game_version\":");
            AppendString(json, gameVersion);
            json.Append(",\"os_family\":");
            AppendString(json, osFamily);
            json.Append(",\"events\":[");
            return Encoding.UTF8.GetBytes(json.ToString());
        }

        /// <summary>Encodes one valid event.</summary>
        public static byte[] EncodeEvent(WireEvent e)
        {
            var json = new StringBuilder(128);
            json.Append("{\"seq\":").Append(JsonNumber.Format(e.Seq)).Append(",\"name\":");
            AppendString(json, e.Name);
            json.Append(",\"elapsed_ms\":").Append(JsonNumber.Format(e.ElapsedMs));
            if (e.Props != null && e.Props.Count > 0)
            {
                string separator = ",\"props\":{";
                foreach (var prop in e.Props)
                {
                    json.Append(separator);
                    AppendString(json, prop.Key);
                    json.Append(':');
                    AppendValue(json, prop.Value);
                    separator = ",";
                }
                json.Append('}');
            }
            json.Append('}');
            return Encoding.UTF8.GetBytes(json.ToString());
        }

        /// <summary>The size of a body without events.</summary>
        public static int SizeOfEmpty(byte[] prefix) => prefix.Length + Suffix.Length;

        /// <summary>How many bytes an event adds to a body that already has some events.</summary>
        public static int SizeOfNext(int eventCount, byte[] encoded) => encoded.Length + (eventCount > 0 ? 1 : 0);

        /// <summary>Joins encoded parts into one body of exactly <paramref name="size"/> bytes.</summary>
        public static byte[] Assemble(byte[] prefix, IReadOnlyList<byte[]> events, int size)
        {
            var body = new byte[size];
            Buffer.BlockCopy(prefix, 0, body, 0, prefix.Length);
            int at = prefix.Length;
            for (int i = 0; i < events.Count; i++)
            {
                if (i > 0)
                {
                    body[at++] = (byte)',';
                }
                Buffer.BlockCopy(events[i], 0, body, at, events[i].Length);
                at += events[i].Length;
            }
            Buffer.BlockCopy(Suffix, 0, body, at, Suffix.Length);
            return body;
        }

        private static void AppendValue(StringBuilder json, PropValue value)
        {
            switch (value.Kind)
            {
                case PropKind.String:
                    AppendString(json, value.Text);
                    break;
                case PropKind.Number:
                    json.Append(JsonNumber.Format(value.Number));
                    break;
                case PropKind.Bool:
                    json.Append(value.Flag ? "true" : "false");
                    break;
                default:
                    throw new InvalidOperationException("Only valid prop values can be encoded.");
            }
        }

        /// <summary>Valid strings hold no control characters, so only quotes and backslashes need escaping.</summary>
        private static void AppendString(StringBuilder json, string s)
        {
            json.Append('"');
            foreach (char c in s)
            {
                if (c == '"' || c == '\\')
                {
                    json.Append('\\');
                }
                json.Append(c);
            }
            json.Append('"');
        }
    }
}
