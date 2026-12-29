using System;
using System.Globalization;
using System.Numerics;
using System.Text;

namespace ZeroAggro.Analytics.Wire
{
    /// <summary>Numbers in the canonical form, ECMAScript's Number::toString.</summary>
    internal static class JsonNumber
    {
        private const double MaxExactInteger = 9007199254740992; // 2^53

        public static string Format(long value) => value.ToString(CultureInfo.InvariantCulture);

        /// <summary>
        /// Formats a finite number as the shortest decimal that round-trips, without an exponent
        /// for 1e-6 &lt;= |value| &lt; 1e21.
        /// </summary>
        public static string Format(double value)
        {
            if (Math.Abs(value) <= MaxExactInteger && Math.Floor(value) == value)
            {
                return Format((long)value); // also turns -0 into 0
            }

            string sign = value < 0 ? "-" : "";
            string digits = ShortestDigits(Math.Abs(value), out int point);

            if (point > 21 || point <= -6)
            {
                string fraction = digits.Length > 1 ? "." + digits.Substring(1) : "";
                string exponentSign = point > 0 ? "e+" : "e-";
                return sign + digits[0] + fraction + exponentSign + Format(Math.Abs(point - 1));
            }
            if (point <= 0)
            {
                return sign + "0." + new string('0', -point) + digits;
            }
            if (point >= digits.Length)
            {
                return sign + digits.PadRight(point, '0');
            }
            return sign + digits.Substring(0, point) + "." + digits.Substring(point);
        }

        /// <summary>
        /// The fewest digits d1d2... for which 0.d1d2... x 10^point is closer to value than to any
        /// other double (Steele and White, "How to print floating-point numbers accurately").
        /// Exact integer arithmetic, because the "R" format of .NET Framework and Mono is neither
        /// shortest nor always correct.
        /// </summary>
        private static string ShortestDigits(double value, out int point)
        {
            long bits = BitConverter.DoubleToInt64Bits(value);
            int biased = (int)(bits >> 52);
            long mantissa = bits & ((1L << 52) - 1);
            // At a power of two the next lower double is only half as far away as the next higher one.
            bool closerBelow = mantissa == 0 && biased > 1;
            if (biased > 0)
            {
                mantissa |= 1L << 52;
            }
            int exponent = Math.Max(biased, 1) - 1075;

            // value = rest / scale; below and above are half the distances to the neighbors.
            BigInteger below = BigInteger.One << Math.Max(exponent, 0);
            BigInteger above = closerBelow ? below * 2 : below;
            BigInteger rest = mantissa * above * 2;
            BigInteger scale = BigInteger.One << (Math.Max(-exponent, 0) + (closerBelow ? 2 : 1));

            // A halfway value rounds to the even mantissa, so the interval then includes its ends.
            bool inclusive = (mantissa & 1) == 0;

            // The estimate is exact or one too low.
            point = (int)Math.Ceiling(Math.Log10(value) - 1e-10);
            if (point >= 0)
            {
                scale *= BigInteger.Pow(10, point);
            }
            else
            {
                BigInteger factor = BigInteger.Pow(10, -point);
                rest *= factor;
                below *= factor;
                above *= factor;
            }
            if (Reaches(rest + above, scale, inclusive))
            {
                scale *= 10;
                point++;
            }

            var digits = new StringBuilder(17);
            while (true)
            {
                int digit = (int)BigInteger.DivRem(rest * 10, scale, out rest);
                below *= 10;
                above *= 10;
                bool lowEnough = Reaches(below, rest, inclusive);
                bool highEnough = Reaches(rest + above, scale, inclusive);
                if (lowEnough || highEnough)
                {
                    int half = (rest * 2).CompareTo(scale);
                    bool nearerAbove = half > 0 || (half == 0 && digit % 2 == 1); // a tie goes to the even digit
                    bool roundUp = highEnough && (!lowEnough || nearerAbove);
                    return digits.Append((char)('0' + digit + (roundUp ? 1 : 0))).ToString();
                }
                digits.Append((char)('0' + digit));
            }
        }

        private static bool Reaches(BigInteger a, BigInteger b, bool inclusive) => inclusive ? a >= b : a > b;
    }
}
