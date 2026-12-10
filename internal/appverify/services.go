package appverify

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// ServicesPath returns the declared-services config location:
// <root>/.reflect/services.yaml (services.yml is also accepted).
func ServicesPath(root string) string {
	p := filepath.Join(root, ".reflect", "services.yaml")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	yml := filepath.Join(root, ".reflect", "services.yml")
	if _, err := os.Stat(yml); err == nil {
		return yml
	}
	return p
}

// HasServicesConfig reports whether a services.yaml/yml exists under root.
func HasServicesConfig(root string) bool {
	_, err := os.Stat(ServicesPath(root))
	return err == nil
}

// Argv is a fixed argument list usable from either a YAML string
// ("go run .") or a YAML sequence (["go", "run", "."]). Strings are split
// on whitespace; there is no shell interpretation (no pipes, globs, or
// variable expansion). Prefer the sequence form for arguments containing
// spaces.
type Argv []string

// UnmarshalYAML accepts a scalar string or a sequence.
func (a *Argv) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.SequenceNode:
		var list []string
		if err := value.Decode(&list); err != nil {
			return err
		}
		*a = Argv(sanitizeArgs(list))
		return nil
	case yaml.ScalarNode:
		var s string
		if err := value.Decode(&s); err != nil {
			return err
		}
		*a = Argv(sanitizeArgs(strings.Fields(s)))
		return nil
	default:
		return fmt.Errorf("appverify: command must be a string or list of strings")
	}
}

// Service is one declared bootsmoke target in .reflect/services.yaml:
//
//	services:
//	  - name: api
//	    command: ["go", "run", "./cmd/api"]
//	    build_command: ["go", "build", "./..."]
//	    readiness_url: "http://127.0.0.1:8080/healthz"   # or: port: 8080
//	    readiness_log: "listening on"                  # alternative ready signal
//	    timeout_seconds: 30
//
// At least one readiness signal (readiness_url, port, or readiness_log) is
// required for an HTTP/log smoke; with none, the declared command is run
// as a one-shot CLI smoke (exit 0 = booted).
type Service struct {
	Name           string `yaml:"name"`
	Command        Argv   `yaml:"command"`
	BuildCommand   Argv   `yaml:"build_command"`
	ReadinessURL   string `yaml:"readiness_url"`
	Port           int    `yaml:"port"`
	ReadinessLog   string `yaml:"readiness_log"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
}

// servicesFile is the on-disk shape of .reflect/services.yaml.
type servicesFile struct {
	Services []Service `yaml:"services"`
}

// LoadServices reads and validates .reflect/services.yaml (or .yml) under
// root. os.ErrNotExist is returned when no file is declared, so callers can
// fall back to the persisted manifest recipe / detection.
func LoadServices(root string) ([]Service, error) {
	raw, err := os.ReadFile(ServicesPath(root)) // #nosec G304 -- path built from caller-provided root
	if err != nil {
		return nil, err
	}
	var f servicesFile
	if err := yaml.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("appverify: parse %s: %w", ServicesPath(root), err)
	}
	if len(f.Services) == 0 {
		return nil, fmt.Errorf("appverify: %s declares no services", ServicesPath(root))
	}
	for i := range f.Services {
		svc := &f.Services[i]
		svc.Name = strings.TrimSpace(svc.Name)
		if svc.Name == "" {
			svc.Name = "app"
		}
		if len(svc.Command) == 0 {
			return nil, fmt.Errorf("appverify: service %q has no command", svc.Name)
		}
		if svc.Port < 0 || svc.Port > 65535 {
			return nil, fmt.Errorf("appverify: service %q port %d out of range", svc.Name, svc.Port)
		}
		svc.ReadinessURL = sanitizeSmokeURL(svc.ReadinessURL)
		svc.ReadinessLog = strings.TrimSpace(svc.ReadinessLog)
		if len(svc.ReadinessLog) > 512 {
			svc.ReadinessLog = svc.ReadinessLog[:512]
		}
		if svc.TimeoutSeconds < 0 {
			return nil, fmt.Errorf("appverify: service %q timeout_seconds must be >= 0", svc.Name)
		}
	}
	return f.Services, nil
}

// PickService returns the named service, or the first declared one when
// name is empty. An unknown name is an error (never a silent fallback to a
// different server than the caller asked to smoke).
func PickService(services []Service, name string) (Service, error) {
	if name == "" {
		return services[0], nil
	}
	for _, svc := range services {
		if svc.Name == name {
			return svc, nil
		}
	}
	return Service{}, fmt.Errorf("appverify: no service named %q (declared: %s)", name, serviceNames(services))
}

func serviceNames(services []Service) string {
	names := make([]string, 0, len(services))
	for _, svc := range services {
		names = append(names, svc.Name)
	}
	return strings.Join(names, ", ")
}

// RecipeFromService converts a declared service into the execution Recipe
// the bootsmoke runner consumes. The declared config is the highest
// priority source: it beats the persisted manifest and detection.
func RecipeFromService(svc Service) Recipe {
	r := Recipe{
		Ecosystem:    "service",
		AppKind:      "web",
		AppLabel:     "declared service " + svc.Name,
		Build:        []string(svc.BuildCommand),
		Start:        []string(svc.Command),
		Port:         svc.Port,
		SmokeURL:     svc.ReadinessURL,
		ReadinessLog: svc.ReadinessLog,
		Notes:        []string{"from .reflect/services.yaml service " + svc.Name},
	}
	switch {
	case r.SmokeURL != "" || svc.Port > 0:
		r.SmokeKind = SmokeHTTP
	case svc.ReadinessLog != "":
		// Log-line readiness without an HTTP target: the runner watches
		// captured output; a process exit before the line is a failure.
		r.SmokeKind = SmokeHTTP
		r.SmokeURL = ""
	default:
		r.SmokeKind = SmokeCLI
		r.AppKind = "cli"
	}
	return r
}
