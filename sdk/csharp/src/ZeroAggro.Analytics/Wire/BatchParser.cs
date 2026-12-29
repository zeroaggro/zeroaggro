using System;
using System.Collections.Generic;
using System.Globalization;
using System.Text;

namespace ZeroAggro.Analytics.Wire
{
    /// <summary>
    /// The strict parser behind <see cref="BatchCodec.Parse"/>. It checks JSON types, unknown
    /// fields, repeated keys and required fields in document order, then hands the values to
    /// <see cref="WireRules"/>, which gives the contract's error precedence.
    /// </summary>
    internal sealed class BatchParser
    {
        private static readonly UTF8Encoding StrictUtf8 =
            new UTF8Encoding(encoderShouldEmitUTF8Identifier: false, throwOnInvalidBytes: true);

        private readonly JsonReader _reader;

        private BatchParser(string json) => _reader = new JsonReader(json);

        public static Batch Parse(byte[] body)
        {
            if (body.Length > WireRules.MaxBatchBytes)
            {
                throw new WireException("", WireCode.TooLarge);
            }
            string json;
            try
            {
                json = StrictUtf8.GetString(body);
            }
            catch (ArgumentException)
            {
                throw new WireException("", WireCode.MalformedJson);
            }

            var parser = new BatchParser(json);
            Batch batch = parser.ReadBatch();
            parser._reader.TakeEnd();
            WireError? error = WireRules.CheckBatch(batch);
            return error is null ? batch : throw new WireException(error);
        }

        private Batch ReadBatch()
        {
            int? version = null;
            string? sessionId = null;
            string gameVersion = "";
            string? osFamily = null;
            List<WireEvent>? events = null;

            ReadObject(_reader.ReadValue(), "", key =>
            {
                switch (key)
                {
                    case "v":
                        version = (int)ReadInteger("v", int.MinValue, int.MaxValue, WireCode.UnsupportedVersion);
                        break;
                    case "session_id":
                        sessionId = ReadText("session_id");
                        break;
                    case "game_version":
                        gameVersion = ReadText("game_version");
                        break;
                    case "os_family":
                        osFamily = ReadText("os_family");
                        break;
                    case "events":
                        events = ReadEvents();
                        break;
                    default:
                        throw new WireException("", WireCode.UnknownField);
                }
            });

            return new Batch(
                version ?? throw Missing("v"),
                sessionId ?? throw Missing("session_id"),
                gameVersion,
                osFamily ?? throw Missing("os_family"),
                events ?? throw Missing("events"));
        }

        private List<WireEvent> ReadEvents()
        {
            if (ReadMember().Kind != JsonKind.ArrayStart)
            {
                throw new WireException("events", WireCode.WrongType);
            }
            var events = new List<WireEvent>();
            if (_reader.TryTake(']'))
            {
                return events;
            }
            do
            {
                events.Add(ReadEvent("events[" + JsonNumber.Format(events.Count) + "]"));
            }
            while (_reader.TryTake(','));
            _reader.Take(']');
            return events;
        }

        private WireEvent ReadEvent(string path)
        {
            int? seq = null;
            string? name = null;
            long? elapsedMs = null;
            SortedDictionary<string, PropValue>? props = null;

            ReadObject(_reader.ReadValue(), path, key =>
            {
                switch (key)
                {
                    case "seq":
                        seq = (int)ReadInteger(path + ".seq", int.MinValue, int.MaxValue, WireCode.OutOfRange);
                        break;
                    case "name":
                        name = ReadText(path + ".name");
                        break;
                    case "elapsed_ms":
                        elapsedMs = ReadInteger(path + ".elapsed_ms", long.MinValue, long.MaxValue, WireCode.OutOfRange);
                        break;
                    case "props":
                        props = ReadProps(path + ".props");
                        break;
                    default:
                        throw new WireException(path, WireCode.UnknownField);
                }
            });

            return new WireEvent(
                seq ?? throw Missing(path + ".seq"),
                name ?? throw Missing(path + ".name"),
                elapsedMs ?? throw Missing(path + ".elapsed_ms"),
                props);
        }

        private SortedDictionary<string, PropValue> ReadProps(string path)
        {
            var props = new SortedDictionary<string, PropValue>(StringComparer.Ordinal);
            ReadObject(ReadMember(), path, key =>
            {
                if (WireRules.CheckPropKey(key) is WireCode code)
                {
                    throw new WireException(path, code);
                }
                props[key] = ReadPropValue(path);
            });
            return props;
        }

        private PropValue ReadPropValue(string path)
        {
            JsonToken token = ReadMember();
            switch (token.Kind)
            {
                case JsonKind.String:
                    return PropValue.Of(token.Text);
                case JsonKind.True:
                    return PropValue.Of(true);
                case JsonKind.False:
                    return PropValue.Of(false);
                case JsonKind.Number:
                    // Overflow is infinity on current runtimes and a failed parse on .NET Framework.
                    if (!double.TryParse(token.Text, NumberStyles.Float, CultureInfo.InvariantCulture, out double number)
                        || double.IsInfinity(number))
                    {
                        throw new WireException(path, WireCode.NotFinite);
                    }
                    return PropValue.Of(number);
                default:
                    throw new WireException(path, WireCode.WrongType);
            }
        }

        /// <summary>Reads the object that <paramref name="start"/> opens; onKey must read each key's value.</summary>
        private void ReadObject(JsonToken start, string path, Action<string> onKey)
        {
            if (start.Kind != JsonKind.ObjectStart)
            {
                throw new WireException(path, WireCode.WrongType);
            }
            if (_reader.TryTake('}'))
            {
                return;
            }
            var seen = new HashSet<string>(StringComparer.Ordinal);
            do
            {
                string key = _reader.ReadString();
                if (!seen.Add(key))
                {
                    throw new WireException(path, WireCode.DuplicateKey);
                }
                onKey(key);
            }
            while (_reader.TryTake(','));
            _reader.Take('}');
        }

        /// <summary>Reads the value after an object key.</summary>
        private JsonToken ReadMember()
        {
            _reader.Take(':');
            return _reader.ReadValue();
        }

        private string ReadText(string field)
        {
            JsonToken token = ReadMember();
            return token.Kind == JsonKind.String ? token.Text : throw new WireException(field, WireCode.WrongType);
        }

        /// <summary>Reads a number written as a plain integer: 1.0 and 1e3 have the wrong type.</summary>
        private long ReadInteger(string field, long min, long max, WireCode rangeCode)
        {
            JsonToken token = ReadMember();
            if (token.Kind != JsonKind.Number || token.Text.IndexOfAny(new[] { '.', 'e', 'E' }) >= 0)
            {
                throw new WireException(field, WireCode.WrongType);
            }
            bool fits = long.TryParse(token.Text, NumberStyles.AllowLeadingSign, CultureInfo.InvariantCulture, out long value)
                && value >= min && value <= max;
            return fits ? value : throw new WireException(field, rangeCode);
        }

        private static WireException Missing(string field) => new WireException(field, WireCode.Missing);
    }
}
