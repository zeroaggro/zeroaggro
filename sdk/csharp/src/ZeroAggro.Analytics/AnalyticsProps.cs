using System;
using System.Collections.Generic;
using ZeroAggro.Analytics.Wire;

namespace ZeroAggro.Analytics
{
    /// <summary>
    /// The properties of one event: a flat set of keys with string, number or boolean values.
    /// </summary>
    /// <remarks>
    /// <para>
    /// An event has at most 16 properties. A key is 1 to 32 characters from
    /// <c>a-z 0-9 . _ -</c> and starts with a letter or digit. A string value is at most 64 bytes
    /// of UTF-8 without control characters. A number must be finite. These rules are checked when
    /// the event is recorded, not by <c>Add</c>.
    /// </para>
    /// <para>
    /// Recording an event copies the properties, so an instance can be changed and reused
    /// afterwards. All members are thread-safe. Never put personal data in properties.
    /// </para>
    /// </remarks>
    public sealed class AnalyticsProps
    {
        private readonly SortedDictionary<string, PropValue> _values =
            new SortedDictionary<string, PropValue>(StringComparer.Ordinal);

        /// <summary>Creates an empty set of properties.</summary>
        public AnalyticsProps()
        {
        }

        /// <summary>Sets a string property, replacing an earlier value of the same key.</summary>
        /// <param name="key">The property key.</param>
        /// <param name="value">The value, at most 64 bytes of UTF-8.</param>
        /// <returns>This instance, for chaining.</returns>
        public AnalyticsProps Add(string key, string value) => Set(key, PropValue.Of(value));

        /// <summary>Sets a number property, replacing an earlier value of the same key.</summary>
        /// <param name="key">The property key.</param>
        /// <param name="value">The value. NaN and infinity make the event invalid.</param>
        /// <returns>This instance, for chaining.</returns>
        public AnalyticsProps Add(string key, double value) => Set(key, PropValue.Of(value));

        /// <summary>
        /// Sets an integer property, replacing an earlier value of the same key. Numbers are sent
        /// as 64-bit floating point: beyond ±2^53 they lose precision, so send larger exact
        /// integers as strings.
        /// </summary>
        /// <param name="key">The property key.</param>
        /// <param name="value">The value.</param>
        /// <returns>This instance, for chaining.</returns>
        public AnalyticsProps Add(string key, long value) => Set(key, PropValue.Of((double)value));

        /// <summary>Sets an integer property, replacing an earlier value of the same key.</summary>
        /// <param name="key">The property key.</param>
        /// <param name="value">The value.</param>
        /// <returns>This instance, for chaining.</returns>
        public AnalyticsProps Add(string key, int value) => Set(key, PropValue.Of((double)value));

        /// <summary>Sets a boolean property, replacing an earlier value of the same key.</summary>
        /// <param name="key">The property key.</param>
        /// <param name="value">The value.</param>
        /// <returns>This instance, for chaining.</returns>
        public AnalyticsProps Add(string key, bool value) => Set(key, PropValue.Of(value));

        internal SortedDictionary<string, PropValue> Snapshot()
        {
            lock (_values)
            {
                return new SortedDictionary<string, PropValue>(_values, StringComparer.Ordinal);
            }
        }

        private AnalyticsProps Set(string key, PropValue value)
        {
            lock (_values)
            {
                // An empty key is invalid too, so a null key invalidates the event instead of throwing.
                _values[key ?? ""] = value;
            }
            return this;
        }
    }
}
