using System;
using System.Text;

namespace ZeroAggro.Analytics.Wire
{
    internal enum JsonKind
    {
        ObjectStart,
        ArrayStart,
        String,
        Number,
        True,
        False,
        Null,
    }

    /// <summary>The start of a JSON value; for a string or number, all of it.</summary>
    internal readonly struct JsonToken
    {
        public JsonToken(JsonKind kind, string text = "")
        {
            Kind = kind;
            Text = text;
        }

        public JsonKind Kind { get; }

        /// <summary>The unescaped string, or the number as written.</summary>
        public string Text { get; }
    }

    /// <summary>
    /// Reads JSON strictly and one step at a time, so a caller can stop at the first problem.
    /// Every syntax error is a <see cref="WireException"/> with <see cref="WireCode.MalformedJson"/>.
    /// </summary>
    internal sealed class JsonReader
    {
        private readonly string _json;
        private int _at;

        public JsonReader(string json) => _json = json;

        /// <summary>Consumes <paramref name="c"/> if it is the next character after whitespace.</summary>
        public bool TryTake(char c)
        {
            if (Peek() != c)
            {
                return false;
            }
            _at++;
            return true;
        }

        public void Take(char c)
        {
            if (!TryTake(c))
            {
                throw Malformed();
            }
        }

        public void TakeEnd()
        {
            if (Peek() != -1)
            {
                throw Malformed();
            }
        }

        public string ReadString()
        {
            Take('"');
            var text = new StringBuilder();
            while (true)
            {
                char c = Next();
                if (c == '"')
                {
                    return text.ToString();
                }
                if (c < 0x20)
                {
                    throw Malformed();
                }
                if (c == '\\')
                {
                    ReadEscape(text);
                }
                else
                {
                    text.Append(c);
                }
            }
        }

        public JsonToken ReadValue()
        {
            int c = Peek();
            switch (c)
            {
                case '{':
                    _at++;
                    return new JsonToken(JsonKind.ObjectStart);
                case '[':
                    _at++;
                    return new JsonToken(JsonKind.ArrayStart);
                case '"':
                    return new JsonToken(JsonKind.String, ReadString());
                case 't':
                    return ReadLiteral("true", JsonKind.True);
                case 'f':
                    return ReadLiteral("false", JsonKind.False);
                case 'n':
                    return ReadLiteral("null", JsonKind.Null);
                default:
                    return new JsonToken(JsonKind.Number, ReadNumber());
            }
        }

        private static WireException Malformed() => new WireException("", WireCode.MalformedJson);

        /// <summary>The next character after whitespace, or -1 at the end.</summary>
        private int Peek()
        {
            while (Current == ' ' || Current == '\t' || Current == '\n' || Current == '\r')
            {
                _at++;
            }
            return Current;
        }

        private int Current => _at < _json.Length ? _json[_at] : -1;

        private char Next()
        {
            if (_at == _json.Length)
            {
                throw Malformed();
            }
            return _json[_at++];
        }

        private JsonToken ReadLiteral(string literal, JsonKind kind)
        {
            if (string.CompareOrdinal(_json, _at, literal, 0, literal.Length) != 0)
            {
                throw Malformed();
            }
            _at += literal.Length;
            return new JsonToken(kind);
        }

        private string ReadNumber()
        {
            int start = _at;
            if (Current == '-')
            {
                _at++;
            }
            if (Current == '0')
            {
                _at++;
            }
            else
            {
                ReadDigits();
            }
            if (Current == '.')
            {
                _at++;
                ReadDigits();
            }
            if (Current == 'e' || Current == 'E')
            {
                _at++;
                if (Current == '+' || Current == '-')
                {
                    _at++;
                }
                ReadDigits();
            }
            return _json.Substring(start, _at - start);
        }

        private void ReadDigits()
        {
            int start = _at;
            while (Current >= '0' && Current <= '9')
            {
                _at++;
            }
            if (_at == start)
            {
                throw Malformed();
            }
        }

        private void ReadEscape(StringBuilder text)
        {
            char c = Next();
            switch (c)
            {
                case '"':
                case '\\':
                case '/':
                    text.Append(c);
                    break;
                case 'b':
                    text.Append('\b');
                    break;
                case 'f':
                    text.Append('\f');
                    break;
                case 'n':
                    text.Append('\n');
                    break;
                case 'r':
                    text.Append('\r');
                    break;
                case 't':
                    text.Append('\t');
                    break;
                case 'u':
                    ReadUnicodeEscape(text);
                    break;
                default:
                    throw Malformed();
            }
        }

        /// <summary>An unpaired surrogate escape becomes U+FFFD, as in the reference decoder.</summary>
        private void ReadUnicodeEscape(StringBuilder text)
        {
            char unit = ReadHexUnit();
            if (char.IsHighSurrogate(unit) && string.CompareOrdinal(_json, _at, "\\u", 0, 2) == 0)
            {
                int second = _at;
                _at += 2;
                char low = ReadHexUnit();
                if (char.IsLowSurrogate(low))
                {
                    text.Append(unit).Append(low);
                    return;
                }
                _at = second; // not a pair: read the second escape on its own
            }
            text.Append(char.IsSurrogate(unit) ? '\uFFFD' : unit);
        }

        private char ReadHexUnit()
        {
            int unit = 0;
            for (int i = 0; i < 4; i++)
            {
                char c = Next();
                int digit = c >= '0' && c <= '9' ? c - '0'
                    : c >= 'a' && c <= 'f' ? c - 'a' + 10
                    : c >= 'A' && c <= 'F' ? c - 'A' + 10
                    : throw Malformed();
                unit = (unit << 4) | digit;
            }
            return (char)unit;
        }
    }
}
