using System.Collections.Generic;

namespace ZeroAggro.Analytics.Wire
{
    internal enum PropKind
    {
        Invalid,
        String,
        Number,
        Bool,
    }

    /// <summary>One prop value. The default value is invalid and never passes validation.</summary>
    internal readonly struct PropValue
    {
        private PropValue(PropKind kind, string text, double number, bool flag)
        {
            Kind = kind;
            Text = text;
            Number = number;
            Flag = flag;
        }

        public PropKind Kind { get; }

        public string Text { get; }

        public double Number { get; }

        public bool Flag { get; }

        public static PropValue Of(string? text) =>
            text is null ? default : new PropValue(PropKind.String, text, 0, false);

        public static PropValue Of(double number) => new PropValue(PropKind.Number, "", number, false);

        public static PropValue Of(bool flag) => new PropValue(PropKind.Bool, "", 0, flag);
    }

    /// <summary>One event as it appears on the wire. Null props equal empty props.</summary>
    internal sealed class WireEvent
    {
        public WireEvent(int seq, string name, long elapsedMs, SortedDictionary<string, PropValue>? props)
        {
            Seq = seq;
            Name = name;
            ElapsedMs = elapsedMs;
            Props = props;
        }

        public int Seq { get; }

        public string Name { get; }

        public long ElapsedMs { get; }

        /// <summary>Sorted ordinally, which is the canonical byte order for the ASCII keys.</summary>
        public SortedDictionary<string, PropValue>? Props { get; }
    }

    /// <summary>One request body.</summary>
    internal sealed class Batch
    {
        public Batch(int version, string sessionId, string gameVersion, string osFamily, IReadOnlyList<WireEvent> events)
        {
            Version = version;
            SessionId = sessionId;
            GameVersion = gameVersion;
            OsFamily = osFamily;
            Events = events;
        }

        public int Version { get; }

        public string SessionId { get; }

        public string GameVersion { get; }

        public string OsFamily { get; }

        public IReadOnlyList<WireEvent> Events { get; }
    }
}
