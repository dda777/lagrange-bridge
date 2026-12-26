package allow

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strconv"
	"unicode/utf8"
)

const (
	maxRuns    = 100000
	maxItemIDs = 512
	maxName    = 100
)

var (
	wholeNumber = regexp.MustCompile(`^(0|[1-9][0-9]{0,19})$`)
	digits      = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// valid checks the raw JSON of one argument. The raw bytes are what is later
// sent to the game, so ids are never converted to numbers here.
func valid(key string, raw json.RawMessage) bool {
	v := bytes.TrimSpace(raw)
	switch key {
	case "module_id", "recipe_id", "ball_id":
		return isID(v)
	case "runs":
		if !wholeNumber.Match(v) {
			return false
		}
		n, err := strconv.Atoi(string(v))
		return err == nil && n >= 1 && n <= maxRuns
	case "item_ids":
		var ids []json.RawMessage
		if json.Unmarshal(v, &ids) != nil || ids == nil || len(ids) > maxItemIDs {
			return false
		}
		for _, id := range ids {
			if !isID(id) {
				return false
			}
		}
		return true
	case "only_runnable", "only_available":
		return string(v) == "true" || string(v) == "false"
	case "name":
		s, ok := text(v)
		return ok && utf8.RuneCountInString(s) <= maxName
	}
	return false
}

// isID accepts a non-negative integer or, for ids too large for a JSON number,
// a string of decimal digits.
func isID(v []byte) bool {
	if s, ok := text(v); ok {
		return digits.MatchString(s)
	}
	return wholeNumber.Match(v)
}

func text(v []byte) (string, bool) {
	if len(v) == 0 || v[0] != '"' {
		return "", false
	}
	var s string
	err := json.Unmarshal(v, &s)
	return s, err == nil
}
