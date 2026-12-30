package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

type source struct {
	label string
	path  string
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	sources := map[string]source{}
	add := func(label, directory string) error {
		entries, err := os.ReadDir(directory)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := strings.ToUpper(entry.Name())
			if entry.IsDir() || !(strings.HasPrefix(name, "LICENSE") || strings.HasPrefix(name, "NOTICE") || strings.HasPrefix(name, "COPYING") || strings.HasPrefix(name, "COPYRIGHT") || name == "SQLITE-LICENSE" || name == "PATENTS") {
				continue
			}
			path := filepath.Join(directory, entry.Name())
			sources[label+"/"+entry.Name()] = source{label: label + "/" + entry.Name(), path: path}
		}
		return nil
	}
	if err := add("ProjectTimeManager2.Go", "."); err != nil {
		return err
	}
	if err := add("swagger-ui-dist 5.17.14", "internal/httpapi/swagger"); err != nil {
		return err
	}
	output, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return err
	}
	goLicenseDir := strings.TrimSpace(string(output))
	if _, err = os.Stat(filepath.Join(goLicenseDir, "LICENSE")); err != nil {
		goLicenseDir = os.Getenv("GO_LICENSE_DIR")
		if goLicenseDir == "" {
			goLicenseDir = "/usr/share/licenses/go"
		}
		if _, err = os.Stat(filepath.Join(goLicenseDir, "LICENSE")); err != nil {
			return fmt.Errorf("Go license unavailable; set GO_LICENSE_DIR: %w", err)
		}
	}
	if err = add("Go standard library", goLicenseDir); err != nil {
		return err
	}
	for _, target := range []string{"linux", "darwin", "windows"} {
		for _, arch := range []string{"amd64", "arm64"} {
			command := exec.Command("go", "list", "-deps", "-f", `{{if and .Module (not .Module.Main)}}{{.Module.Path}}|{{.Module.Version}}|{{.Module.Dir}}|{{.Dir}}{{end}}`, "./internal/auth", "./internal/sqlite")
			command.Env = append(os.Environ(), "GOOS="+target, "GOARCH="+arch)
			output, err := command.Output()
			if err != nil {
				return fmt.Errorf("go list %s/%s: %w", target, arch, err)
			}
			for _, line := range strings.Split(string(output), "\n") {
				if line == "" {
					continue
				}
				parts := strings.SplitN(line, "|", 4)
				if len(parts) != 4 {
					return fmt.Errorf("unexpected go list output: %s", line)
				}
				label := parts[0] + " " + parts[1]
				if err := add(label, parts[2]); err != nil {
					return err
				}
				relative, err := filepath.Rel(parts[2], parts[3])
				if err != nil {
					return err
				}
				if relative != "." {
					if err := add(label+"/"+filepath.ToSlash(relative), parts[3]); err != nil {
						return err
					}
				}
			}
		}
	}
	labels := make([]string, 0, len(sources))
	for label := range sources {
		labels = append(labels, label)
	}
	sort.Strings(labels)
	var result bytes.Buffer
	result.WriteString("License notices for ProjectTimeManager2.Go and dependencies.\n")
	for _, label := range labels {
		content, err := os.ReadFile(sources[label].path)
		if err != nil {
			return err
		}
		fmt.Fprintf(&result, "\n===== %s =====\n\n", label)
		result.Write(content)
		result.WriteByte('\n')
	}
	return os.WriteFile("internal/httpapi/notices.txt", result.Bytes(), 0644)
}
