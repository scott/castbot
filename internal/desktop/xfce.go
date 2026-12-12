package desktop

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// startDesktopWM starts an Xfce session on display. It returns nil when the
// session is not installed, so the caller can start the smaller window manager.
// The home directory holds the desktop icons and is removed by the caller.
func startDesktopWM(display, xauth, workspace, launchToken string) (*exec.Cmd, string) {
	session, err := exec.LookPath("xfce4-session")
	if err != nil {
		return nil, ""
	}
	dbus, err := exec.LookPath("dbus-run-session")
	if err != nil {
		return nil, ""
	}
	home, err := os.MkdirTemp("", "castbot-desk-")
	if err != nil {
		return nil, ""
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(home)
		}
	}()
	for _, dir := range []string{
		filepath.Join(home, "Desktop"),
		filepath.Join(home, ".config"),
		filepath.Join(home, ".cache"),
		filepath.Join(home, ".local", "share"),
		filepath.Join(home, "run"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, ""
		}
	}
	curlCfg := ""
	if launchToken != "" {
		curlCfg = filepath.Join(home, ".launch-curl")
		body := "header = \"" + HeaderLaunchToken + ": " + launchToken + "\"\n"
		if err := os.WriteFile(curlCfg, []byte(body), 0o600); err != nil {
			return nil, ""
		}
	}
	writeLaunchers(filepath.Join(home, "Desktop"), workspace, curlCfg)
	cmd := exec.Command(dbus, "--", session)
	cmd.Env = append(os.Environ(),
		"DISPLAY="+display,
		"XAUTHORITY="+xauth,
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
		"XDG_RUNTIME_DIR="+filepath.Join(home, "run"),
	)
	if workspace != "" {
		cmd.Dir = workspace
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, ""
	}
	keep = true
	return cmd, home
}

func writeLaunchers(dir, workspace, curlCfg string) {
	browser := "curl -fsS -m 5 -X POST " + shellQuote("http://"+Addr()+"/launch?name=browser")
	if curlCfg != "" {
		browser = "curl -fsS -m 5 -K " + shellQuote(curlCfg) + " -X POST " + shellQuote("http://"+Addr()+"/launch?name=browser")
	}
	term := "xterm"
	if _, err := exec.LookPath("xfce4-terminal"); err == nil {
		term = "xfce4-terminal --working-directory=" + shellQuote(workspace)
	} else if workspace != "" {
		term = "xterm -e sh -c " + shellQuote("cd "+shellQuote(workspace)+"; exec bash")
	}
	files := "thunar"
	if workspace != "" {
		files = "thunar " + shellQuote(workspace)
	}
	writeDesktop(dir, "browser.desktop", "Browser", browser)
	writeDesktop(dir, "terminal.desktop", "Terminal", term)
	writeDesktop(dir, "files.desktop", "Files", files)
}

func writeDesktop(dir, name, title, execLine string) {
	body := "[Desktop Entry]\nType=Application\nName=" + title + "\nExec=" + execLine + "\nTerminal=false\n"
	_ = os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700)
}

func shellQuote(s string) string {
	out := "'"
	for _, r := range s {
		if r == '\'' {
			out += `'\''`
			continue
		}
		out += string(r)
	}
	return out + "'"
}
