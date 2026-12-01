// Package openurl opens a URL in the user's default browser using only the
// standard library.
package openurl

import (
	"fmt"
	"os/exec"
	"runtime"
)

// command returns the program and arguments that open url on the given OS.
func command(goos, url string) (string, []string, error) {
	switch goos {
	case "darwin":
		return "open", []string{url}, nil
	case "windows":
		return "rundll32", []string{"url.dll,FileProtocolHandler", url}, nil
	case "linux", "freebsd", "openbsd", "netbsd":
		return "xdg-open", []string{url}, nil
	}
	return "", nil, fmt.Errorf("opening a browser is not supported on %s", goos)
}

// Open starts the browser and returns without waiting for it to exit.
func Open(url string) error {
	name, args, err := command(runtime.GOOS, url)
	if err != nil {
		return err
	}
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait() // reap the child so it does not linger as a zombie
	return nil
}
