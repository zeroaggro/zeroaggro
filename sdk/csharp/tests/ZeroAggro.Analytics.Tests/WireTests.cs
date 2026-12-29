using System;
using System.Collections.Generic;
using System.Globalization;
using System.Linq;
using System.Text;
using Xunit;
using ZeroAggro.Analytics.Wire;

namespace ZeroAggro.Analytics.Tests
{
    /// <summary>Contract rules the shared fixtures leave open.</summary>
    public class WireTests
    {
        private const string SessionId = "00000000-0000-4000-8000-000000000000";

        [Theory]
        [InlineData(0, "0")]
        [InlineData(-0.0, "0")]
        [InlineData(-1, "-1")]
        [InlineData(0.1, "0.1")]
        [InlineData(0.1 + 0.2, "0.30000000000000004")]
        [InlineData(-273.15, "-273.15")]
        [InlineData(123456.789, "123456.789")]
        [InlineData(1e-6, "0.000001")]
        [InlineData(1.5e-6, "0.0000015")]
        [InlineData(9.99e-7, "9.99e-7")]
        [InlineData(1e-7, "1e-7")]
        [InlineData(-1.25e-10, "-1.25e-10")]
        [InlineData(9007199254740992, "9007199254740992")]
        [InlineData(1152921504606846976, "1152921504606847000")]
        [InlineData(1e20, "100000000000000000000")]
        [InlineData(123456789012345680000.0, "123456789012345680000")]
        [InlineData(1e21, "1e+21")]
        [InlineData(1.5e300, "1.5e+300")]
        [InlineData(double.MaxValue, "1.7976931348623157e+308")]
        [InlineData(double.Epsilon, "5e-324")]
        [InlineData(4.4e-323, "4.4e-323")] // subnormal
        [InlineData(2.2250738585072014e-308, "2.2250738585072014e-308")] // smallest normal
        [InlineData(5.684341886080802e-14, "5.684341886080802e-14")] // 2^-44: uneven neighbors
        [InlineData(2.98023223876953125e-8, "2.9802322387695312e-8")] // 2^-25: a tie goes to the even digit
        [InlineData(1125899906842624.25, "1125899906842624.2")]
        [InlineData(1125899906842624.75, "1125899906842624.8")]
        public void Numbers_use_the_ECMAScript_form(double value, string expected)
        {
            Assert.Equal(expected, JsonNumber.Format(value));
        }

        [Fact]
        public void Numbers_round_trip_whatever_the_current_culture()
        {
            CultureInfo before = CultureInfo.CurrentCulture;
            try
            {
                CultureInfo.CurrentCulture = new CultureInfo("de-DE");
                var random = new Random(253);
                var bytes = new byte[8];
                for (int i = 0; i < 20_000; i++)
                {
                    random.NextBytes(bytes);
                    double value = BitConverter.ToDouble(bytes);
                    if (double.IsFinite(value))
                    {
                        Assert.Equal(value, double.Parse(JsonNumber.Format(value), CultureInfo.InvariantCulture));
                    }
                }
            }
            finally
            {
                CultureInfo.CurrentCulture = before;
            }
        }

        [Theory]
        [InlineData("a\ud800", WireCode.BadFormat)]
        [InlineData("\udc00a", WireCode.BadFormat)]
        [InlineData("\ude00\ud83d", WireCode.BadFormat)]
        [InlineData("a\uFFFDb", WireCode.BadFormat)]
        [InlineData("\u0000", WireCode.BadFormat)]
        [InlineData("\u001f", WireCode.BadFormat)]
        [InlineData("\u007f", WireCode.BadFormat)]
        [InlineData("\u009f", WireCode.BadFormat)]
        [InlineData("\u00a0", null)]
        [InlineData("\U0001F600", null)]
        [InlineData("", null)]
        public void Prop_strings_are_checked_as_Unicode(string value, object? expected)
        {
            Assert.Equal((WireCode?)expected, WireRules.CheckPropValue(PropValue.Of(value)));
        }

        [Theory]
        [InlineData(@"\ud800A", "\uFFFDA")]
        [InlineData(@"\ud800\u0041", "\uFFFDA")]
        [InlineData(@"\ud800\ud83d\ude00", "\uFFFD\U0001F600")]
        [InlineData(@"\uDE00", "\uFFFD")]
        [InlineData(@"\b\f\n\r\t\/", "\b\f\n\r\t/")]
        public void Reader_decodes_escapes_like_the_reference_decoder(string escaped, string expected)
        {
            Assert.Equal(expected, new JsonReader("\"" + escaped + "\"").ReadString());
        }

        [Theory]
        [InlineData("01")]
        [InlineData("+1")]
        [InlineData("1.")]
        [InlineData(".5")]
        [InlineData("1e")]
        [InlineData("-")]
        [InlineData("tru")]
        [InlineData("\"\\x\"")]
        [InlineData("\"\\u12g4\"")]
        [InlineData("\"a\tb\"")]
        [InlineData("\"open")]
        [InlineData("1,")]
        public void Malformed_values_are_rejected(string value)
        {
            string body = "{\"v\":1,\"session_id\":\"" + SessionId + "\",\"os_family\":\"web\",\"events\":"
                + "[{\"seq\":1,\"name\":\"e\",\"elapsed_ms\":0,\"props\":{\"k\":" + value + "}}]}";

            WireError error = Assert.Throws<WireException>(() => BatchCodec.Parse(Encoding.UTF8.GetBytes(body))).Error;

            Assert.Equal(WireCode.MalformedJson, error.Code);
        }

        [Fact]
        public void Errors_never_contain_input()
        {
            const string marker = "zzmarkerzz";
            string body = "{\"v\":1,\"" + marker + "\":1}";

            var error = Assert.Throws<WireException>(() => BatchCodec.Parse(Encoding.UTF8.GetBytes(body)));

            Assert.DoesNotContain(marker, error.ToString(), StringComparison.Ordinal);
        }

        [Fact]
        public void Encode_rejects_a_batch_that_outgrows_the_size_limit()
        {
            var props = new SortedDictionary<string, PropValue>(StringComparer.Ordinal);
            for (int i = 0; i < WireRules.MaxPropsPerEvent; i++)
            {
                props["k" + i] = PropValue.Of(new string('"', 64)); // 128 bytes once escaped
            }
            WireEvent[] events = Enumerable.Range(1, 50).Select(seq => new WireEvent(seq, "e", 0, props)).ToArray();

            var error = Assert.Throws<WireException>(
                () => BatchCodec.Encode(new Batch(1, SessionId, "", "web", events))).Error;

            Assert.Equal(WireCode.TooLarge, error.Code);
        }

        [Theory]
        [InlineData("za_pub_0123456789abcdef0123456789abcdef", true)]
        [InlineData("za_pub_0123456789ABCDEF0123456789abcdef", false)]
        [InlineData("za_pub_0123456789abcdef0123456789abcde", false)]
        [InlineData("za_pub_0123456789abcdef0123456789abcdef\n", false)]
        [InlineData("za_sec_0123456789abcdef0123456789abcdef", false)]
        [InlineData("", false)]
        public void Public_keys_are_checked(string key, bool expected)
        {
            Assert.Equal(expected, WireRules.IsPublicKey(key));
        }
    }
}
