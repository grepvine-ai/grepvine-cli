// Copyright 2026 Treeverse, Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

// configKey is one setting of the configuration file, as its config field
// and tags describe it. Adding a setting means adding a field to config.
type configKey struct {
	name   string
	env    []string
	secret bool
	index  int
}

func (k configKey) field(cfg *config) reflect.Value {
	return reflect.ValueOf(cfg).Elem().Field(k.index)
}

var configKeys = func() []configKey {
	fields := reflect.TypeFor[config]()
	keys := make([]configKey, fields.NumField())
	for i := range keys {
		field := fields.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		keys[i] = configKey{
			name:   name,
			env:    strings.Split(field.Tag.Get("env"), ","),
			secret: field.Tag.Get("secret") == "true",
			index:  i,
		}
	}
	return keys
}()

var configValidators = map[string]func(string) error{
	"endpoint": validateEndpoint,
}

var configNormalizers = map[string]func(string) string{
	"endpoint": func(value string) string { return strings.TrimRight(value, "/") },
}

// validate reports whether value may be saved for k.
func (k configKey) validate(value string) error {
	if validate := configValidators[k.name]; validate != nil {
		return validate(value)
	}
	return nil
}

// normalize cleans a value from any source before gv decides whether it is
// set, so an endpoint of "/" counts as unset.
func (k configKey) normalize(value string) string {
	if normalize := configNormalizers[k.name]; normalize != nil {
		return normalize(value)
	}
	return value
}

// display never shows a secret in full: only enough of its start to tell
// keys apart.
func (k configKey) display(value string) string {
	if !k.secret || value == "" {
		return value
	}
	if len(value) <= 16 {
		return "****"
	}
	return value[:8] + "****"
}

func lookupConfigKey(name string) (configKey, error) {
	names := make([]string, len(configKeys))
	for i, key := range configKeys {
		if key.name == name {
			return key, nil
		}
		names[i] = key.name
	}
	return configKey{}, fmt.Errorf("unknown configuration key %q; use one of: %s", name, strings.Join(names, ", "))
}

func validateEndpoint(value string) error {
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("endpoint %q must be an http or https URL, such as %s", value, defaultEndpoint)
	}
	return nil
}

// configValue returns the value gv uses for key and where it comes from: an
// environment variable, the configuration file, or the default.
func (a *app) configValue(key configKey, cfg config) (value, source string) {
	for _, name := range key.env {
		if value := key.normalize(a.getenv(name)); value != "" {
			return value, name
		}
	}
	if value := key.normalize(key.field(&cfg).String()); value != "" {
		return value, "config file"
	}
	defaults := configDefaults
	if value := key.normalize(key.field(&defaults).String()); value != "" {
		return value, "default"
	}
	return "", ""
}

func completeConfigKey(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	names := make([]string, len(configKeys))
	for i, key := range configKeys {
		names[i] = key.name
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}

func newConfigCommand(a *app) *cobra.Command {
	command := &cobra.Command{
		Use:   "config",
		Short: "Show and change the configuration file",
		Long: `Show and change the configuration file: the file passed with --config, else
$XDG_CONFIG_HOME/grepvine/gv.yaml, else ~/.config/grepvine/gv.yaml. The file is
optional: environment variables override its settings, and can stand in for it.

The file holds named profiles, each with its own settings. gv uses the profile
passed with --profile, else $GREPVINE_PROFILE, else the file's current profile
(gv config profile use), else the profile named default.`,
	}
	command.AddCommand(
		newConfigListCommand(a),
		newConfigGetCommand(a),
		newConfigSetCommand(a),
		newConfigUnsetCommand(a),
		newConfigProfileCommand(a),
	)
	return command
}

func newConfigListCommand(a *app) *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "Show every setting, its value and where the value comes from",
		Args:    cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			file, _, err := a.loadConfigFile()
			if err != nil {
				return err
			}
			profile, profileSource, err := a.selectedProfile(file)
			if err != nil {
				return err
			}
			cfg := file.Profiles[profile]
			table := tabwriter.NewWriter(a.stdout, 0, 8, 2, ' ', 0)
			fmt.Fprintln(table, "KEY\tVALUE\tSOURCE")
			fmt.Fprintf(table, "profile\t%s\t%s\n", profile, profileSource)
			for _, key := range configKeys {
				value, source := a.configValue(key, cfg)
				value = key.display(value)
				if value == "" {
					value, source = "-", "-"
				}
				fmt.Fprintf(table, "%s\t%s\t%s\n", key.name, value, source)
			}
			return table.Flush()
		},
	}
}

func newConfigGetCommand(a *app) *cobra.Command {
	return &cobra.Command{
		Use:               "get KEY",
		Short:             "Print the value gv uses for a setting",
		Long:              "Print the value gv uses for a setting. An API key is shown only in part.",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeConfigKey,
		RunE: func(_ *cobra.Command, args []string) error {
			key, err := lookupConfigKey(args[0])
			if err != nil {
				return err
			}
			cfg, _, err := a.loadConfig()
			if err != nil {
				return err
			}
			value, source := a.configValue(key, cfg)
			if value == "" {
				return &exitError{code: 1, err: fmt.Errorf("%s is not set; set it with gv config set %s VALUE", key.name, key.name)}
			}
			if source != "config file" && source != "default" {
				fmt.Fprintf(a.stderr, "From %s.\n", source)
			}
			fmt.Fprintln(a.stdout, key.display(value))
			return nil
		},
	}
}

func newConfigSetCommand(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "set KEY VALUE",
		Short: "Save a setting in the configuration file",
		Long: `Save a setting in the configuration file. Pass - as VALUE to read the
value from standard input, which keeps an API key out of your shell history.`,
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: completeConfigKey,
		RunE: func(_ *cobra.Command, args []string) error {
			key, err := lookupConfigKey(args[0])
			if err != nil {
				return err
			}
			value := args[1]
			if value == "-" {
				line, err := bufio.NewReader(a.stdin).ReadString('\n')
				if err != nil && !errors.Is(err, io.EOF) {
					return fmt.Errorf("read %s from standard input: %w", key.name, err)
				}
				value = strings.TrimSpace(line)
			}
			if value == "" {
				return fmt.Errorf("%s needs a value; to remove it, run gv config unset %s", key.name, key.name)
			}
			if err := key.validate(value); err != nil {
				return err
			}
			cfg, _, err := a.loadConfig()
			if err != nil {
				return err
			}
			key.field(&cfg).SetString(value)
			if err := a.saveConfig(cfg); err != nil {
				return err
			}
			a.warnIfEnvironmentOverrides(key)
			return nil
		},
	}
}

func newConfigUnsetCommand(a *app) *cobra.Command {
	return &cobra.Command{
		Use:               "unset KEY",
		Short:             "Remove a setting from the configuration file",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeConfigKey,
		RunE: func(_ *cobra.Command, args []string) error {
			key, err := lookupConfigKey(args[0])
			if err != nil {
				return err
			}
			cfg, _, err := a.loadConfig()
			if err != nil {
				return err
			}
			key.field(&cfg).SetString("")
			if err := a.saveConfig(cfg); err != nil {
				return err
			}
			a.warnIfEnvironmentOverrides(key)
			return nil
		},
	}
}

func (a *app) completeProfile(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	file, _, err := a.loadConfigFile()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return slices.Sorted(maps.Keys(file.Profiles)), cobra.ShellCompDirectiveNoFileComp
}

func newConfigProfileCommand(a *app) *cobra.Command {
	command := &cobra.Command{
		Use:   "profile",
		Short: "List, select and remove profiles of the configuration file",
		Long: `List, select and remove profiles of the configuration file. Create a
profile by saving a setting in it: gv login --profile NAME, or
gv config set --profile NAME KEY VALUE.`,
	}
	command.AddCommand(
		&cobra.Command{
			Use:     "ls",
			Aliases: []string{"list"},
			Short:   "List the profiles; * marks the one gv uses",
			Args:    cobra.NoArgs,
			RunE: func(_ *cobra.Command, _ []string) error {
				file, _, err := a.loadConfigFile()
				if err != nil {
					return err
				}
				selected, _, err := a.selectedProfile(file)
				if err != nil {
					return err
				}
				names := slices.Sorted(maps.Keys(file.Profiles))
				if !slices.Contains(names, selected) {
					names = append(names, selected)
				}
				table := tabwriter.NewWriter(a.stdout, 0, 8, 2, ' ', 0)
				fmt.Fprintln(table, "\tPROFILE\tENDPOINT")
				for _, name := range names {
					marker := ""
					if name == selected {
						marker = "*"
					}
					endpoint := strings.TrimRight(file.Profiles[name].Endpoint, "/")
					if endpoint == "" {
						endpoint = defaultEndpoint
					}
					fmt.Fprintf(table, "%s\t%s\t%s\n", marker, name, endpoint)
				}
				return table.Flush()
			},
		},
		&cobra.Command{
			Use:               "use PROFILE",
			Short:             "Make a profile the one gv uses when --profile and GREPVINE_PROFILE are not set",
			Args:              cobra.ExactArgs(1),
			ValidArgsFunction: a.completeProfile,
			RunE: func(_ *cobra.Command, args []string) error {
				file, path, err := a.loadConfigFile()
				if err != nil {
					return err
				}
				name := args[0]
				if _, ok := file.Profiles[name]; !ok && name != defaultProfile {
					return fmt.Errorf("no profile %q; create it with gv login --profile %s, or gv config set --profile %s KEY VALUE", name, name, name)
				}
				file.CurrentProfile = name
				if name == defaultProfile {
					file.CurrentProfile = ""
				}
				if err := writeConfigFile(path, file); err != nil {
					return err
				}
				if a.getenv("GREPVINE_PROFILE") != "" {
					fmt.Fprintln(a.stderr, "Note: GREPVINE_PROFILE is set and takes precedence.")
				}
				return nil
			},
		},
		&cobra.Command{
			Use:               "rm PROFILE",
			Aliases:           []string{"remove"},
			Short:             "Remove a profile and its settings",
			Args:              cobra.ExactArgs(1),
			ValidArgsFunction: a.completeProfile,
			RunE: func(_ *cobra.Command, args []string) error {
				file, path, err := a.loadConfigFile()
				if err != nil {
					return err
				}
				name := args[0]
				if _, ok := file.Profiles[name]; !ok {
					return fmt.Errorf("no profile %q", name)
				}
				delete(file.Profiles, name)
				if file.CurrentProfile == name {
					file.CurrentProfile = ""
				}
				return writeConfigFile(path, file)
			},
		},
	)
	return command
}

// warnIfEnvironmentOverrides tells the user when a change to the file has no
// effect because an environment variable takes precedence.
func (a *app) warnIfEnvironmentOverrides(key configKey) {
	for _, name := range key.env {
		if key.normalize(a.getenv(name)) != "" {
			fmt.Fprintf(a.stderr, "Note: %s is set and takes precedence over %s in the configuration file.\n", name, key.name)
			return
		}
	}
}
