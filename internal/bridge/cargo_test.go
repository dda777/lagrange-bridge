package bridge

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func cargoItems(rows ...string) []byte {
	return []byte(`{"items":[` + strings.Join(rows, ",") + `]}`)
}

func TestAggregateCargo(t *testing.T) {
	for name, tc := range map[string]struct {
		in      []byte
		want    string
		skipped int
	}{
		"empty": {in: cargoItems(), want: `{"items":[]}`},
		"stacks of a type are summed across containers, sorted by type": {
			in: cargoItems(
				`{"type_id":9,"type_name":"Silica","quantity":2.5,"unit":"kg","item_id":1,"container_id":11}`,
				`{"type_id":3,"type_name":"Lens","quantity":1,"unit":"units","item_id":2,"container_id":12,"volume":4,"is_fuel":true}`,
				`{"type_id":9,"type_name":"Silica","quantity":4,"unit":"kg","item_id":3,"container_id":13}`),
			want: `{"items":[{"type_id":3,"type_name":"Lens","quantity":1,"unit":"units"},{"type_id":9,"type_name":"Silica","quantity":6.5,"unit":"kg"}]}`,
		},
		"name and unit are cut": {
			in:   cargoItems(`{"type_id":1,"type_name":"` + strings.Repeat("я", 80) + `","quantity":1,"unit":"` + strings.Repeat("u", 20) + `"}`),
			want: `{"items":[{"type_id":1,"type_name":"` + strings.Repeat("я", 64) + `","quantity":1,"unit":"` + strings.Repeat("u", 16) + `"}]}`,
		},
		"rows without a usable type_id or quantity are skipped": {
			in: cargoItems(
				`{"quantity":1}`, `{"type_id":null,"quantity":1}`, `{"type_id":0,"quantity":1}`, `{"type_id":-4,"quantity":1}`,
				`{"type_id":1.5,"quantity":1}`, `{"type_id":"7","quantity":1}`, `{"type_id":99999999999999999999,"quantity":1}`,
				`{"type_id":7}`, `{"type_id":7,"quantity":null}`, `{"type_id":7,"quantity":-1}`, `{"type_id":7,"quantity":"5"}`,
				`{"type_id":7,"quantity":1e999}`, `{"type_id":9007199254740992,"quantity":1}`, `5`, `null`,
				`{"type_id":8,"quantity":0}`),
			want:    `{"items":[{"type_id":8,"type_name":"","quantity":0,"unit":""}]}`,
			skipped: 15,
		},
		"the largest type_id the site can hold": {
			in:   cargoItems(`{"type_id":9007199254740991,"quantity":1}`),
			want: `{"items":[{"type_id":9007199254740991,"type_name":"","quantity":1,"unit":""}]}`,
		},
		"a sum that is no longer a number": {
			in:      cargoItems(`{"type_id":1,"quantity":1e308}`, `{"type_id":1,"quantity":1e308}`),
			want:    `{"items":[{"type_id":1,"type_name":"","quantity":1e+308,"unit":""}]}`,
			skipped: 1,
		},
	} {
		got, stats, err := aggregateCargo(tc.in)
		if err != nil || string(got) != tc.want || stats.skipped != tc.skipped || stats.cut != 0 {
			t.Errorf("%s: %s %+v %v", name, got, stats, err)
		}
	}
}

func TestAggregateCargoRefusesOtherShapes(t *testing.T) {
	for _, in := range []string{``, `[]`, `{}`, `{"items":null}`, `{"items":"x"}`, `{"code":"ok"}`} {
		if got, _, err := aggregateCargo([]byte(in)); err == nil {
			t.Errorf("%q: %s", in, got)
		}
	}
}

func TestAggregateCargoIsStableForPermutedInput(t *testing.T) {
	var rows []string
	for i := range 200 {
		rows = append(rows, fmt.Sprintf(`{"type_id":%d,"type_name":"T","quantity":%g,"unit":"kg"}`, 1+i%7, 0.1*float64(i)+1e-7/float64(i+1)))
	}
	want, _, err := aggregateCargo(cargoItems(rows...))
	if err != nil || len(want) == 0 {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 20 {
		r.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
		if got, _, _ := aggregateCargo(cargoItems(rows...)); string(got) != string(want) {
			t.Fatalf("%s\n%s", got, want)
		}
	}
}

func TestAggregateCargoLeaksNothingElse(t *testing.T) {
	raw := fixture("list_cargo")
	got, stats, err := aggregateCargo([]byte(raw))
	if err != nil || stats != (cargoStats{}) {
		t.Fatalf("%+v %v", stats, err)
	}
	var in struct {
		Containers []struct{ Name string }
	}
	if err := json.Unmarshal([]byte(raw), &in); err != nil || len(in.Containers) == 0 {
		t.Fatal("no containers in the fixture", err)
	}
	secrets := []string{"item_id", "container", "volume", "is_fuel", "720000000001", "730000000001"}
	for _, c := range in.Containers {
		secrets = append(secrets, c.Name)
	}
	for _, s := range secrets {
		if strings.Contains(string(got), s) {
			t.Errorf("%q is sent", s)
		}
	}
}

func TestAggregateCargoKeepsTheLargestTypes(t *testing.T) {
	var rows []string
	// Type 1000 has the smallest quantity.
	for i := 1; i <= maxCargoRows+1; i++ {
		q := i + 10
		if i == 1000 {
			q = 1
		}
		rows = append(rows, fmt.Sprintf(`{"type_id":%d,"quantity":%d}`, i, q))
	}
	got, stats, err := aggregateCargo(cargoItems(rows...))
	var out struct {
		Items []struct {
			TypeID int `json:"type_id"`
		}
	}
	if err != nil || json.Unmarshal(got, &out) != nil {
		t.Fatal(err)
	}
	ids := make([]int, len(out.Items))
	for i, item := range out.Items {
		ids[i] = item.TypeID
	}
	if len(ids) != 2000 || stats.cut != 1 || !slices.IsSorted(ids) || slices.Contains(ids, 1000) {
		t.Errorf("%d rows, %+v", len(ids), stats)
	}
}
