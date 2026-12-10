package notify

import "testing"

func TestSplitNotice(t *testing.T) {
	cases := map[string][2]string{
		"[INFO] :floppy_disk: file uploaded": {"INFO :floppy_disk:", "file uploaded"},
		"[ERROR] boom":                       {"ERROR", "boom"},
		"no tag":                             {"", "no tag"},
	}
	for in, want := range cases {
		if title, body := SplitNotice(in); title != want[0] || body != want[1] {
			t.Errorf("SplitNotice(%q) = %q, %q", in, title, body)
		}
	}
}

func TestDisabled(t *testing.T) {
	for _, tok := range []string{"", "  ", "changeit"} {
		if NewDiscord(tok, "u").Enabled() {
			t.Errorf("token %q must disable the webhook", tok)
		}
	}
	if !NewDiscord("123/abc", "u").Enabled() {
		t.Error("a real token must enable the webhook")
	}
}
