namespace ZeroAggro.Analytics
{
    /// <summary>The player's decision about anonymous analytics.</summary>
    public enum AnalyticsConsent
    {
        /// <summary>The player has not decided yet. Nothing is recorded or sent.</summary>
        Undecided,

        /// <summary>The player agreed. A session is active and events are sent.</summary>
        Accepted,

        /// <summary>The player refused. Nothing is recorded or sent.</summary>
        Declined,
    }
}
