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

func TestEveryEventHasAGroup(t *testing.T) {
	want := map[string]string{"industry_job_ready": "industry", "server_shutdown": "messages"}
	for _, name := range Events() {
		if eventGroups[name] != want[name] || want[name] == "" {
			t.Errorf("%s: group %q", name, eventGroups[name])
		}
	}
	if got := EventGroups(); !slices.Equal(got, []string{"industry", "messages"}) {
		t.Errorf("%q", got)
	}
}
