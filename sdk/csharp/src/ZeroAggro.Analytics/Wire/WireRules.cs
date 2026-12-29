using System;
using System.Text;

namespace ZeroAggro.Analytics.Wire
{
    /// <summary>
    /// The value rules and limits of wire contract version 1. Each <c>Check</c> returns the first
    /// violation in the contract's order, or null. Lengths are UTF-8 bytes.
    /// </summary>
    internal static class WireRules
    {
        public const int SchemaVersion = 1;
        public const int MaxBatchBytes = 64 * 1024;
        public const int MaxEventsPerBatch = 50;
        public const long MaxElapsedMs = 7L * 24 * 60 * 60 * 1000;
        public const int MaxPropsPerEvent = 16;

        private const int MaxGameVersionBytes = 32;
        private const int MaxEventNameBytes = 64;
        private const int MaxPropKeyBytes = 32;
        private const int MaxPropStringBytes = 64;
        private const string PublicKeyPrefix = "za_pub_";
        private const int PublicKeyHexDigits = 32;

        public static bool IsPublicKey(string s)
        {
            if (s.Length != PublicKeyPrefix.Length + PublicKeyHexDigits
                || !s.StartsWith(PublicKeyPrefix, StringComparison.Ordinal))
            {
                return false;
            }
            for (int i = PublicKeyPrefix.Length; i < s.Length; i++)
            {
                if (!IsLowerHex(s[i]))
                {
                    return false;
                }
            }
            return true;
        }

        public static WireError? CheckBatch(Batch batch)
        {
            if (batch.Version != SchemaVersion)
            {
                return new WireError("v", WireCode.UnsupportedVersion);
            }
            if (!IsSessionId(batch.SessionId))
            {
                return new WireError("session_id", WireCode.BadFormat);
            }
            if (CheckGameVersion(batch.GameVersion) is WireCode versionCode)
            {
                return new WireError("game_version", versionCode);
            }
            if (!IsOsFamily(batch.OsFamily))
            {
                return new WireError("os_family", WireCode.BadFormat);
            }
            if (batch.Events.Count < 1 || batch.Events.Count > MaxEventsPerBatch)
            {
                return new WireError("events", WireCode.BadCount);
            }
            for (int i = 0; i < batch.Events.Count; i++)
            {
                WireError? error = CheckEvent(batch.Events[i]);
                if (error is null && i > 0 && batch.Events[i].Seq <= batch.Events[i - 1].Seq)
                {
                    error = new WireError("seq", WireCode.NotIncreasing);
                }
                if (error != null)
                {
                    return new WireError("events[" + JsonNumber.Format(i) + "]." + error.Field, error.Code);
                }
            }
            return null;
        }

        /// <summary>Checks one event on its own. The error's field is relative to the event.</summary>
        public static WireError? CheckEvent(WireEvent e)
        {
            if (e.Seq < 1)
            {
                return new WireError("seq", WireCode.OutOfRange);
            }
            if (CheckIdentifier(e.Name, MaxEventNameBytes) is WireCode nameCode)
            {
                return new WireError("name", nameCode);
            }
            if (e.ElapsedMs < 0 || e.ElapsedMs > MaxElapsedMs)
            {
                return new WireError("elapsed_ms", WireCode.OutOfRange);
            }
            if (e.Props is null)
            {
                return null;
            }
            if (e.Props.Count > MaxPropsPerEvent)
            {
                return new WireError("props", WireCode.BadCount);
            }
            foreach (var prop in e.Props)
            {
                if ((CheckPropKey(prop.Key) ?? CheckPropValue(prop.Value)) is WireCode propCode)
                {
                    return new WireError("props", propCode);
                }
            }
            return null;
        }

        /// <summary>At most 32 bytes of printable ASCII without a leading or trailing space.</summary>
        public static WireCode? CheckGameVersion(string s)
        {
            if (Encoding.UTF8.GetByteCount(s) > MaxGameVersionBytes)
            {
                return WireCode.TooLong;
            }
            foreach (char c in s)
            {
                if (c < 0x20 || c > 0x7e)
                {
                    return WireCode.BadFormat;
                }
            }
            return s.Length > 0 && (s[0] == ' ' || s[s.Length - 1] == ' ') ? WireCode.BadFormat : (WireCode?)null;
        }

        public static WireCode? CheckPropKey(string key) => CheckIdentifier(key, MaxPropKeyBytes);

        public static WireCode? CheckPropValue(PropValue value)
        {
            switch (value.Kind)
            {
                case PropKind.String:
                    return CheckPropString(value.Text);
                case PropKind.Number:
                    return double.IsNaN(value.Number) || double.IsInfinity(value.Number)
                        ? WireCode.NotFinite
                        : (WireCode?)null;
                case PropKind.Bool:
                    return null;
                default:
                    return WireCode.WrongType;
            }
        }

        private static WireCode? CheckPropString(string s)
        {
            if (Encoding.UTF8.GetByteCount(s) > MaxPropStringBytes)
            {
                return WireCode.TooLong;
            }
            for (int i = 0; i < s.Length; i++)
            {
                char c = s[i];
                if (char.IsHighSurrogate(c) && i + 1 < s.Length && char.IsLowSurrogate(s[i + 1]))
                {
                    i++;
                }
                else if (c < 0x20 || (c >= 0x7f && c <= 0x9f) || c == '\uFFFD' || char.IsSurrogate(c))
                {
                    return WireCode.BadFormat;
                }
            }
            return null;
        }

        /// <summary>The shape shared by event names and prop keys: [a-z0-9][a-z0-9._-]*.</summary>
        private static WireCode? CheckIdentifier(string s, int maxBytes)
        {
            if (Encoding.UTF8.GetByteCount(s) > maxBytes)
            {
                return WireCode.TooLong;
            }
            for (int i = 0; i < s.Length; i++)
            {
                char c = s[i];
                bool alphanumeric = (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9');
                if (!alphanumeric && (i == 0 || (c != '.' && c != '_' && c != '-')))
                {
                    return WireCode.BadFormat;
                }
            }
            return s.Length == 0 ? WireCode.BadFormat : (WireCode?)null;
        }

        /// <summary>A random (version 4) UUID in canonical lowercase form.</summary>
        private static bool IsSessionId(string s)
        {
            if (s.Length != 36)
            {
                return false;
            }
            for (int i = 0; i < s.Length; i++)
            {
                char c = s[i];
                bool ok;
                switch (i)
                {
                    case 8:
                    case 13:
                    case 18:
                    case 23:
                        ok = c == '-';
                        break;
                    case 14:
                        ok = c == '4';
                        break;
                    case 19:
                        ok = c == '8' || c == '9' || c == 'a' || c == 'b';
                        break;
                    default:
                        ok = IsLowerHex(c);
                        break;
                }
                if (!ok)
                {
                    return false;
                }
            }
            return true;
        }

        private static bool IsOsFamily(string s)
        {
            switch (s)
            {
                case "windows":
                case "linux":
                case "macos":
                case "android":
                case "ios":
                case "web":
                case "other":
                    return true;
                default:
                    return false;
            }
        }

        private static bool IsLowerHex(char c) => (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f');
    }
}
