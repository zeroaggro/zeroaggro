package update

import "time"

// SetRetryDelay replaces the 2 s pause before a feed retry, so tests do not
// sleep.
func SetRetryDelay(c *Client, d time.Duration) { c.retryDelay = d }

// SetDownloadIdle replaces the 1 min idle timeout of Download.
func SetDownloadIdle(c *Client, d time.Duration) { c.idle = d }
