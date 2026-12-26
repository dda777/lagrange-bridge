package allow

import (
	"slices"
	"testing"
)

func TestEventList(t *testing.T) {
	if got := Events(); !slices.Equal(got, []string{"industry_job_ready", "server_shutdown"}) {
		t.Errorf("%q", got)
	}
	Events()[0] = "chat_message"
	if EventAllowed("chat_message") || !EventAllowed("server_shutdown") {
		t.Error("the list can be changed from outside")
	}
}
