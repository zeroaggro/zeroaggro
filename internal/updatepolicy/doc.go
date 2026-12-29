// Package updatepolicy holds the update settings that the installers of the
// signed release feed share: the self-updater of the agent and the
// bare-metal relay (internal/selfupdate) and the cloud and relay host
// updater (internal/hostupdate). That is the maintenance Window,
// FeedErrorCode (the status code each reports for a feed error) and, for
// the two self-updating programs, the Settings of their "update" config
// block with its defaults and bounds; the decision itself (majors only
// notify, min_update_from, downgrades) stays in update.Evaluate, the one
// trust path (ADR 0009, ADR 0010).
package updatepolicy
