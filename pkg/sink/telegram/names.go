package telegram

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const sinkNamePrefix = "telegram:"

// SinkName returns the stable sink ID for a chat: "telegram:<chat_id>".
func SinkName(chatID int64) string {
	return sinkNamePrefix + strconv.FormatInt(chatID, 10)
}

// ParseSinkName is the inverse of SinkName. It accepts only the canonical
// form SinkName produces, with a non-zero chat ID.
func ParseSinkName(name string) (int64, error) {
	rest, ok := strings.CutPrefix(name, sinkNamePrefix)
	if !ok {
		return 0, fmt.Errorf("telegram: sink name %q lacks the %q prefix", name, sinkNamePrefix)
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || id == 0 || strconv.FormatInt(id, 10) != rest {
		return 0, fmt.Errorf("telegram: sink name %q has an invalid chat ID", name)
	}
	return id, nil
}

// ChatIDsFor returns the chats an issue with routeTags goes to, sorted and
// without duplicates. Each tag found in routes contributes its chat (zero
// entries are ignored). If no tag matches, defaultChatID is used unless it
// is zero, in which case the result is empty.
func ChatIDsFor(routeTags []string, routes map[string]int64, defaultChatID int64) []int64 {
	var out []int64
	for _, t := range routeTags {
		if id, ok := routes[t]; ok && id != 0 {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		if defaultChatID == 0 {
			return nil
		}
		return []int64{defaultChatID}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
