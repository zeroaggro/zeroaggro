using System;
using System.Collections.Generic;
using System.IO;
using System.Linq;
using System.Text;
using System.Text.Json;
using Xunit;
using ZeroAggro.Analytics.Wire;

namespace ZeroAggro.Analytics.Tests
{
    /// <summary>Pins the codec to public/pkg/analytics/testdata, the contract shared with the server.</summary>
    public class GoldenFixtureTests
    {
        private static readonly Dictionary<string, JsonElement> Accepted = LoadCases("accept_cases.json");
        private static readonly Dictionary<string, JsonElement> Invalid = LoadCases("invalid_cases.json");

        public static TheoryData<string> AcceptedNames => new(Accepted.Keys);

        public static TheoryData<string> InvalidNames => new(Invalid.Keys);

        [Theory]
        [InlineData("valid_minimal.json")]
        [InlineData("valid_session_and_levels.json")]
        [InlineData("valid_boundaries.json")]
        [InlineData("valid_max_size.json")]
        public void Valid_fixture_round_trips_byte_for_byte(string file)
        {
            byte[] fixture = File.ReadAllBytes(PathOf(file));

            Assert.Equal(fixture, BatchCodec.Encode(BatchCodec.Parse(fixture)));
        }

        [Fact]
        public void Every_valid_fixture_is_covered()
        {
            string[] files = Directory.GetFiles(PathOf(""), "valid_*.json").Select(f => Path.GetFileName(f)!).Order().ToArray();

            Assert.Equal(
                new[] { "valid_boundaries.json", "valid_max_size.json", "valid_minimal.json", "valid_session_and_levels.json" },
                files);
        }

        [Theory]
        [MemberData(nameof(AcceptedNames))]
        public void Accepted_body_encodes_to_its_canonical_form(string name)
        {
            JsonElement c = Accepted[name];
            byte[] body = Encoding.UTF8.GetBytes(c.GetProperty("body").GetString()!);
            byte[] canonical = Encoding.UTF8.GetBytes(c.GetProperty("canonical").GetString()!);

            Assert.Equal(canonical, BatchCodec.Encode(BatchCodec.Parse(body)));
            Assert.Equal(canonical, BatchCodec.Encode(BatchCodec.Parse(canonical)));
        }

        [Theory]
        [MemberData(nameof(InvalidNames))]
        public void Invalid_body_is_rejected_with_the_pinned_field_and_code(string name)
        {
            JsonElement c = Invalid[name];
            string code = c.GetProperty("code").GetString()!;

            WireError error = Assert.Throws<WireException>(() => BatchCodec.Parse(BodyOf(c))).Error;

            Assert.Equal(c.GetProperty("field").GetString(), error.Field);
            Assert.Equal(Enum.Parse<WireCode>(code.Replace("_", ""), ignoreCase: true), error.Code);
        }

        [Fact]
        public void Invalid_cases_cover_every_code()
        {
            var covered = Invalid.Values.Select(c => c.GetProperty("code").GetString()!.Replace("_", "")).Distinct();

            Assert.Equal(
                Enum.GetNames<WireCode>().Select(n => n.ToLowerInvariant()).Order(),
                covered.Order());
        }

        private static byte[] BodyOf(JsonElement c)
        {
            byte[] body = c.TryGetProperty("body_base64", out JsonElement base64)
                ? base64.GetBytesFromBase64()
                : Encoding.UTF8.GetBytes(c.GetProperty("body").GetString()!);
            return c.TryGetProperty("pad_to_bytes", out JsonElement size)
                ? Enumerable.Repeat((byte)' ', size.GetInt32() - body.Length).Concat(body).ToArray()
                : body;
        }

        private static Dictionary<string, JsonElement> LoadCases(string file)
        {
            using JsonDocument document = JsonDocument.Parse(File.ReadAllBytes(PathOf(file)));
            return document.RootElement.GetProperty("cases").EnumerateArray()
                .ToDictionary(c => c.GetProperty("name").GetString()!, c => c.Clone());
        }

        private static string PathOf(string file) => Path.Combine(AppContext.BaseDirectory, "testdata", file);
    }
}
