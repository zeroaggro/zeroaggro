namespace ZeroAggro.Analytics
{
    /// <summary>
    /// The coarse operating system family sent with every batch. No version, device or model is
    /// ever sent.
    /// </summary>
    public enum OsFamily
    {
        /// <summary>
        /// Detect the family at runtime. Runtimes that report Android or iOS as plain Linux or
        /// macOS (such as some Mono-based engines) should set the family explicitly.
        /// </summary>
        Auto,

        /// <summary>Windows.</summary>
        Windows,

        /// <summary>Linux.</summary>
        Linux,

        /// <summary>macOS.</summary>
        MacOS,

        /// <summary>Android.</summary>
        Android,

        /// <summary>iOS and iPadOS.</summary>
        IOS,

        /// <summary>A web browser (WebAssembly).</summary>
        Web,

        /// <summary>Anything else, for example a console.</summary>
        Other,
    }
}
