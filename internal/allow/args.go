package allow

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	maxRuns    = 100000
	maxItemIDs = 512
	maxName    = 100
	// maxDistance is in metres.
	maxDistance = 100000
)

// lookCategories are the only categories of objects the game may be asked for:
// celestials (wrecks), entities (containers) and asteroids (ore). Ships are not
// among them.
var lookCategories = []string{"2", "11", "25"}

var (
	wholeNumber = regexp.MustCompile(`^(0|[1-9][0-9]{0,19})$`)
	digits      = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// valid checks the raw JSON of one argument. The raw bytes are what is later
// sent to the game, so ids are never converted to numbers here.
func valid(key string, raw json.RawMessage) bool {
	if !json.Valid(raw) {
		return false
	}
	// Only the whitespace JSON knows: the raw bytes are sent on as they are.
	v := bytes.Trim(raw, " \t\r\n")
	switch key {
	case "module_id", "recipe_id", "ball_id":
		return isID(v)
	case "runs":
		if !wholeNumber.Match(v) {
			return false
		}
		n, err := strconv.Atoi(string(v))
		return err == nil && n >= 1 && n <= maxRuns
	case "distance":
		if !wholeNumber.Match(v) {
			return false
		}
		n, err := strconv.Atoi(string(v))
		return err == nil && n >= 1 && n <= maxDistance
	case "category_ids":
		var ids []json.RawMessage
		if json.Unmarshal(v, &ids) != nil || len(ids) == 0 {
			return false
		}
		return !slices.ContainsFunc(ids, func(id json.RawMessage) bool { return !slices.Contains(lookCategories, string(id)) })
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
	if len(v) == 0 || v[0] != '"' || !utf8.Valid(v) || loneSurrogate(v) {
		return "", false
	}
	var s string
	err := json.Unmarshal(v, &s)
	return s, err == nil
}

// loneSurrogate reports a \u escape that is half of a UTF-16 pair. The decoder
// would silently replace it, so the text checked would not be the text sent.
// v must be valid JSON.
func loneSurrogate(v []byte) bool {
	escape := func(i int) rune {
		if i+6 > len(v) || v[i] != '\\' || v[i+1] != 'u' {
			return -1
		}
		n, err := strconv.ParseUint(string(v[i+2:i+6]), 16, 16)
		if err != nil {
			return -1
		}
		return rune(n)
	}
	for i := 0; i < len(v); i++ {
		if v[i] != '\\' {
			continue
		}
		r := escape(i)
		switch {
		case r < 0:
			i++
		case !utf16.IsSurrogate(r):
			i += 5
		case utf16.DecodeRune(r, escape(i+6)) == utf8.RuneError:
			return true
		default:
			i += 11
		}
	}
	return false
}
