namespace ZeroAggro.Analytics
{
    /// <summary>How an attempt at a level ended.</summary>
    public enum LevelOutcome
    {
        /// <summary>The player completed the level (<c>"pass"</c>).</summary>
        Pass,

        /// <summary>The player lost (<c>"fail"</c>).</summary>
        Fail,

        /// <summary>The player left before the level ended (<c>"abandon"</c>).</summary>
        Abandon,
    }
}
