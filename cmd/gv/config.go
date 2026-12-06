// Copyright 2026 Treeverse, Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// config is the configuration file. Each field is a setting: yaml names
// it, env lists the environment variables that override it, first match
// wins, and secret keeps gv config from printing it in full.
type config struct {
	Endpoint     string `yaml:"endpoint,omitempty" env:"GREPVINE_API_ENDPOINT"`
	APIKey       string `yaml:"api_key,omitempty" env:"GREPVINE_API_KEY" secret:"true"`
	AgentSecret  string `yaml:"agent_secret,omitempty" env:"GREPVINE_AGENT_SECRET" secret:"true"`
	Organization string `yaml:"organization,omitempty" env:"GREPVINE_ORGANIZATION"`
}

// configFile is the configuration file: named profiles of settings.
type configFile struct {
	Profiles map[string]config `yaml:"profiles,omitempty"`
}

// defaultProfile is the profile gv uses when neither --profile nor
// GREPVINE_PROFILE names one.
const defaultProfile = "default"

// configDefaults holds the values used when neither the environment nor the
// file sets a setting.
var configDefaults = config{Endpoint: defaultEndpoint}

// resolvedConfigPath returns the configuration file: --config, else gv.yaml
// in the grepvine directory under $XDG_CONFIG_HOME (when absolute, as the XDG
// specification asks) or ~/.config.
func (a *app) resolvedConfigPath() (string, error) {
	if a.configPath != "" {
		return a.configPath, nil
	}
	if xdg := strings.TrimSpace(a.getenv("XDG_CONFIG_HOME")); filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "grepvine", "gv.yaml"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find home directory: %w; set HOME or XDG_CONFIG_HOME, or pass --config", err)
	}
	return filepath.Join(home, ".config", "grepvine", "gv.yaml"), nil
}

// selectedProfile returns the profile gv uses and what selects it:
// --profile, else GREPVINE_PROFILE, else the default profile.
func (a *app) selectedProfile() (name, source string, err error) {
	switch {
	case a.profile != "":
		name, source = a.profile, "--profile"
	case a.getenv("GREPVINE_PROFILE") != "":
		name, source = a.getenv("GREPVINE_PROFILE"), "GREPVINE_PROFILE"
	default:
		return defaultProfile, "default", nil
	}
	if err := validateProfileName(name); err != nil {
		return "", "", fmt.Errorf("%s: %w", source, err)
	}
	return name, source, nil
}

// profileFlag returns " --profile NAME" for the selected profile, to add to
// a suggested gv command, or nothing for the default profile.
func (a *app) profileFlag() string {
	name, _, err := a.selectedProfile()
	if err != nil || name == defaultProfile {
		return ""
	}
	return " --profile " + name
}

// profileNamePattern is what a profile name may be: letters, digits, '_'
// and '-'.
var profileNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func validateProfileName(name string) error {
	if !profileNamePattern.MatchString(name) {
		return fmt.Errorf("profile name %q must be one or more letters, digits, '_' or '-'", name)
	}
	return nil
}

// readConfigFile reads the configuration file at path. A missing file is an
// empty configuration.
func readConfigFile(path string) (configFile, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return configFile{}, nil
	}
	if err != nil {
		return configFile{}, fmt.Errorf("read configuration: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return configFile{}, fmt.Errorf("inspect configuration: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return configFile{}, fmt.Errorf("configuration %s must have mode 0600", path)
	}
	file, err := parseConfigFile(data)
	if err != nil {
		return configFile{}, fmt.Errorf("configuration %s: %w", path, err)
	}
	return file, nil
}

// parseConfigFile decodes the configuration file, checking its keys first so
// that a mistake is reported in the file's own terms.
func parseConfigFile(data []byte) (configFile, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var raw map[string]any
	// An empty file is a valid, empty configuration.
	if err := decoder.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return configFile{}, nil
		}
		return configFile{}, fmt.Errorf("parse YAML: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return configFile{}, errors.New("holds more than one YAML document; keep one")
	}
	for key := range raw {
		if key == "profiles" {
			continue
		}
		if _, err := lookupConfigKey(key); err == nil {
			return configFile{}, fmt.Errorf("setting %q is outside profiles; move the settings under \"profiles: default:\"", key)
		}
		return configFile{}, fmt.Errorf("unknown key %q; the file holds only \"profiles\"", key)
	}
	profiles, ok := raw["profiles"].(map[string]any)
	if raw["profiles"] != nil && !ok {
		return configFile{}, errors.New("profiles must map profile names to settings")
	}
	for name, settings := range profiles {
		if err := validateProfileName(name); err != nil {
			return configFile{}, err
		}
		values, ok := settings.(map[string]any)
		if settings != nil && !ok {
			return configFile{}, fmt.Errorf("profile %q must map settings to values", name)
		}
		for key, value := range values {
			if _, err := lookupConfigKey(key); err != nil {
				return configFile{}, fmt.Errorf("profile %q: %w", name, err)
			}
			if _, ok := value.(string); !ok && value != nil {
				return configFile{}, fmt.Errorf("profile %q: %s must be a string", name, key)
			}
		}
	}
	var file configFile
	if err := yaml.Unmarshal(data, &file); err != nil {
		return configFile{}, fmt.Errorf("parse YAML: %w", err)
	}
	return file, nil
}

// loadConfigFile reads the configuration file and returns it with its path.
// When no file is named and no home directory is known, there is no file:
// the path is empty and the environment alone configures gv.
func (a *app) loadConfigFile() (configFile, string, error) {
	path, err := a.resolvedConfigPath()
	if err != nil {
		return configFile{}, "", nil //nolint:nilerr // no home directory means no file: the environment alone configures gv, and saveConfig reports the error
	}
	file, err := readConfigFile(path)
	if err == nil && a.configPath == "" {
		a.noteMovedConfig(path)
	}
	return file, path, err
}

// noteMovedConfig tells the user, once, about settings gv no longer reads:
// the file of earlier releases and GREPVINE_CONFIG.
func (a *app) noteMovedConfig(path string) {
	if a.notedMovedConfig {
		return
	}
	a.notedMovedConfig = true
	if fileExists(path) {
		return
	}
	if old := a.getenv("GREPVINE_CONFIG"); old != "" {
		fmt.Fprintf(a.stderr, "Note: GREPVINE_CONFIG is no longer read; pass --config %s, or move its settings under \"profiles: default:\" in %s.\n", old, path)
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	if old := filepath.Join(home, ".grepvine", "config.yaml"); fileExists(old) {
		fmt.Fprintf(a.stderr, "Note: gv no longer reads %s; move its settings under \"profiles: default:\" in %s, or run gv login.\n", old, path)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// loadConfig returns the settings of the selected profile and the file's
// path.
func (a *app) loadConfig() (config, string, error) {
	file, path, err := a.loadConfigFile()
	if err != nil {
		return config{}, path, err
	}
	cfg, _, _, err := a.profileSettings(file, path)
	return cfg, path, err
}

// profileSettings returns the settings of the selected profile, its name and
// what selects it. A profile the file does not define is refused, unless it
// is the default profile or the command creates it (a.createProfile).
func (a *app) profileSettings(file configFile, path string) (cfg config, name, source string, err error) {
	name, source, err = a.selectedProfile()
	if err != nil {
		return config{}, "", "", err
	}
	cfg, ok := file.Profiles[name]
	if ok || name == defaultProfile || a.createProfile {
		return cfg, name, source, nil
	}
	available := "none"
	if len(file.Profiles) > 0 {
		available = strings.Join(slices.Sorted(maps.Keys(file.Profiles)), ", ")
	}
	where := path
	if where == "" {
		where = "the configuration (no file: set HOME or XDG_CONFIG_HOME, or pass --config)"
	}
	if source == "GREPVINE_PROFILE" {
		return config{}, "", "", fmt.Errorf("no profile %q (from GREPVINE_PROFILE) in %s (profiles: %s); unset GREPVINE_PROFILE or create it with gv login --profile %s", name, where, available, name)
	}
	return config{}, "", "", fmt.Errorf("no profile %q in %s (profiles: %s); create it with gv login --profile %s", name, where, available, name)
}

// saveConfig replaces the settings of the selected profile, keeping the
// other profiles. A profile left with no settings is removed.
func (a *app) saveConfig(cfg config) error {
	if _, err := a.resolvedConfigPath(); err != nil {
		return err
	}
	file, path, err := a.loadConfigFile()
	if err != nil {
		return err
	}
	name, _, err := a.selectedProfile()
	if err != nil {
		return err
	}
	if file.Profiles == nil {
		file.Profiles = map[string]config{}
	}
	if cfg == (config{}) {
		delete(file.Profiles, name)
	} else {
		file.Profiles[name] = cfg
	}
	return writeConfigFile(path, file)
}

func writeConfigFile(path string, file configFile) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create configuration directory: %w", err)
	}
	var encoded bytes.Buffer
	encoder := yaml.NewEncoder(&encoded)
	encoder.SetIndent(2)
	if err := encoder.Encode(file); err != nil {
		return fmt.Errorf("encode configuration: %w", err)
	}
	data := encoded.Bytes()
	temporary, err := os.CreateTemp(filepath.Dir(path), ".config-*")
	if err != nil {
		return fmt.Errorf("create configuration: %w", err)
	}
	temporaryPath := temporary.Name()
	keep := false
	defer func() {
		_ = temporary.Close()
		if !keep {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err = temporary.Chmod(0o600); err != nil {
		return fmt.Errorf("secure configuration: %w", err)
	}
	if _, err = temporary.Write(data); err != nil {
		return fmt.Errorf("write configuration: %w", err)
	}
	if err = temporary.Sync(); err != nil {
		return fmt.Errorf("sync configuration: %w", err)
	}
	if err = temporary.Close(); err != nil {
		return fmt.Errorf("close configuration: %w", err)
	}
	if err = os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("publish configuration: %w", err)
	}
	keep = true
	return nil
}

// endpointAndKey resolves every setting. At most one of the API key and the
// agent secret is left set: the one from the environment wins over the one
// from the file, and two from the same place are refused, since they act as
// different identities.
func (a *app) endpointAndKey() (config, string, error) {
	cfg, path, err := a.loadConfig()
	if err != nil {
		return config{}, path, err
	}
	var resolved config
	sources := map[string]string{}
	for _, key := range configKeys {
		value, source := a.configValue(key, cfg)
		key.field(&resolved).SetString(value)
		sources[key.name] = source
	}
	if resolved.APIKey == "" || resolved.AgentSecret == "" {
		return resolved, path, nil
	}
	keyFromFile, secretFromFile := sources["api_key"] == "config file", sources["agent_secret"] == "config file"
	switch {
	case keyFromFile && !secretFromFile:
		resolved.APIKey = ""
	case secretFromFile && !keyFromFile:
		resolved.AgentSecret = ""
	case keyFromFile:
		return config{}, path, fmt.Errorf("both an API key and an agent secret are set in %s; keep one:\n  gv config unset agent_secret   (act as yourself)\n  gv config unset api_key        (act as the agent)", path)
	default:
		return config{}, path, fmt.Errorf("both %s and %s are set; unset one", sources["api_key"], sources["agent_secret"])
	}
	return resolved, path, nil
}
