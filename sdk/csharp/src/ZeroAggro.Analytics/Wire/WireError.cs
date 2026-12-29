using System;

namespace ZeroAggro.Analytics.Wire
{
    /// <summary>Why input violates the contract. Names match the contract's snake_case codes.</summary>
    internal enum WireCode
    {
        TooLarge,
        MalformedJson,
        WrongType,
        UnknownField,
        DuplicateKey,
        Missing,
        UnsupportedVersion,
        BadFormat,
        TooLong,
        OutOfRange,
        NotIncreasing,
        NotFinite,
        BadCount,
    }

    /// <summary>
    /// One contract violation. <see cref="Field"/> is a JSON path built only from the contract's
    /// own names and array indexes, never from input.
    /// </summary>
    internal sealed class WireError
    {
        public WireError(string field, WireCode code)
        {
            Field = field;
            Code = code;
        }

        public string Field { get; }

        public WireCode Code { get; }
    }

    /// <summary>Thrown by <see cref="BatchCodec"/> for input that violates the contract.</summary>
    internal sealed class WireException : Exception
    {
        public WireException(WireError error)
            : base("analytics: " + error.Field + ": " + error.Code)
        {
            Error = error;
        }

        public WireException(string field, WireCode code)
            : this(new WireError(field, code))
        {
        }

        public WireError Error { get; }
    }
}
