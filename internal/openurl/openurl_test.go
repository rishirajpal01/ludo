package openurl

import "testing"

func TestCommand(t *testing.T) {
	for goos, want := range map[string]string{"darwin": "open", "windows": "rundll32", "linux": "xdg-open"} {
		name, args, err := command(goos, "http://x")
		if err != nil || name != want || args[len(args)-1] != "http://x" {
			t.Errorf("%s: got %q %v %v", goos, name, args, err)
		}
	}
	if _, _, err := command("plan9", "http://x"); err == nil {
		t.Error("unsupported OS must return an error")
	}
}
