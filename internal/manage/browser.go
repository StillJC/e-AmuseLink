package manage

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"time"
)

// OpenBrowser asks the desktop to open link in the default browser. It returns an error if there is no desktop to
// ask, or if the opener could not be run or failed within a few seconds; an opener still running then is left to
// finish. Tests replace it.
var OpenBrowser = func(link string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		// The URL protocol handler, as the shell uses for links; it keeps the fragment, which "start" can lose.
		cmd = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", link)
	case "darwin":
		cmd = exec.Command("open", link)
	default:
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return errors.New("no desktop session")
		}
		cmd = exec.Command("xdg-open", link)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		return nil
	}
}
