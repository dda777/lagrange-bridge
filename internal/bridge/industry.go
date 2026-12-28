package bridge

import "github.com/dda777/lagrange-bridge/internal/reply"

// This file is all that is made of the game's list_industry reply for a
// snapshot: the fields the site knows, in the form it keeps them.

// maxIndustry is the most the site keeps, as JSON.
const maxIndustry = 64 << 10

// normalizeIndustry turns a list_industry reply into what a snapshot holds.
func normalizeIndustry(raw []byte) ([]byte, error) {
	return reply.Industry(raw, maxIndustry)
}
