package collector_test

import (
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
)

func TestTemplate(t *testing.T) {
	known := func(name string) bool { return name == "entity" || name == "state" }
	vals := map[string]string{"entity": "sensor.door", "state": "unavailable"}
	cases := []struct {
		name, src, want, wantErr string
	}{
		{"literal", "Door offline", "Door offline", ""},
		{"placeholders", "{entity} is {state}", "sensor.door is unavailable", ""},
		{"escaped braces", "{{x}} {entity} }}", "{x} sensor.door }", ""},
		{"adjacent", "{entity}{state}", "sensor.doorunavailable", ""},
		{"empty", "", "", ""},
		{"unknown", "{entitty}", "", "unknown placeholder {entitty}"},
		{"unclosed", "a {entity", "", `unclosed "{" at byte 2`},
		{"lone close", "a } b", "", `lone "}" at byte 2`},
		{"empty name", "{}", "", "unknown placeholder {}"},
		{"too long", strings.Repeat("a", collector.MaxTemplateLen+1), "", "must be at most 4096 bytes"},
		{"longest", strings.Repeat("a", collector.MaxTemplateLen), strings.Repeat("a", collector.MaxTemplateLen), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpl, err := collector.ParseTemplate(tc.src, known)
			if tc.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tc.wantErr) {
					t.Fatalf("ParseTemplate err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := tmpl.Render(vals); got != tc.want {
				t.Fatalf("Render = %q, want %q", got, tc.want)
			}
			if tmpl.Empty() != (tc.src == "") {
				t.Fatalf("Empty = %v", tmpl.Empty())
			}
		})
	}
}

func TestTemplateMissingValueAndUses(t *testing.T) {
	tmpl, err := collector.ParseTemplate("{entity}: {state}", func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if got := tmpl.Render(map[string]string{"entity": "x"}); got != "x: " {
		t.Fatalf("Render = %q", got)
	}
	if got := tmpl.Render(nil); got != ": " {
		t.Fatalf("Render(nil) = %q", got)
	}
	if !tmpl.Uses("entity") || !tmpl.Uses("state") || tmpl.Uses("area") || tmpl.Uses("") {
		t.Fatal("Uses reports wrong placeholders")
	}
	if (collector.Template{}).Uses("entity") {
		t.Fatal("zero Template uses a placeholder")
	}
}

func TestLiteralTemplate(t *testing.T) {
	if l := collector.LiteralTemplate("backup {job}"); l.Empty() || l.Render(map[string]string{"job": "x"}) != "backup {job}" || l.Uses("job") {
		t.Fatalf("LiteralTemplate renders %q", l.Render(nil))
	}
	if !collector.LiteralTemplate("").Empty() || !(collector.Template{}).Empty() {
		t.Fatal("empty literal is not Empty")
	}
}
