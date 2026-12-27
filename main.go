package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"
	"time"

	"github.com/openshift-kni/olm-annotation-lint/pkg/linter"
	"github.com/openshift-kni/olm-annotation-lint/pkg/reporter"
	"github.com/openshift-kni/olm-annotation-lint/pkg/rules"
	"gopkg.in/yaml.v3"
)

var version = "dev"

func displayVersion(ldflag string, info *debug.BuildInfo, ok bool) string {
	if ldflag != "" && ldflag != "dev" {
		return ldflag
	}
	if !ok || info == nil {
		if ldflag == "" {
			return "dev"
		}
		return ldflag
	}
	v := info.Main.Version
	if v == "" || v == "(devel)" {
		if ldflag == "" {
			return "dev"
		}
		return ldflag
	}
	return v
}

func currentVersion() string {
	info, ok := debug.ReadBuildInfo()
	return displayVersion(version, info, ok)
}

func splitAndTrim(s string) []string {
	parts := strings.Split(s, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

type stringOrList []string

func (s *stringOrList) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		*s = splitAndTrim(value.Value)
		return nil
	}
	var list []string
	if err := value.Decode(&list); err != nil {
		return err
	}
	*s = list
	return nil
}

type ruleConfig struct {
	Enabled  *bool  `yaml:"enabled"`
	Severity string `yaml:"severity"`
}

type config struct {
	Path    stringOrList          `yaml:"path"`
	Exclude stringOrList          `yaml:"exclude"`
	Allow   stringOrList          `yaml:"allow"`
	Strict  *bool                 `yaml:"strict"`
	Format  string                `yaml:"format"`
	Rules   map[string]ruleConfig `yaml:"rules"`
}

func loadConfig(path string) (*config, error) {
	data, err := os.ReadFile(path) //nolint:gosec // config path is user-specified CLI input
	if err != nil {
		return nil, err
	}
	var cfg config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}
	return &cfg, nil
}

func discoverConfig() (*config, error) {
	cfg, err := loadConfig(".olm-lint.yaml")
	if err == nil {
		return cfg, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return nil, nil
}

func ruleConfigsFrom(cfg *config) (map[string]linter.RuleConfig, error) {
	if cfg == nil || len(cfg.Rules) == 0 {
		return nil, nil
	}
	out := make(map[string]linter.RuleConfig, len(cfg.Rules))
	for key, rc := range cfg.Rules {
		converted := linter.RuleConfig{Enabled: rc.Enabled}
		if rc.Severity != "" {
			sev, err := rules.ParseSeverity(rc.Severity)
			if err != nil {
				return nil, fmt.Errorf("rules.%s.severity: %w", key, err)
			}
			converted.Severity = &sev
		}
		out[key] = converted
	}
	return out, nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func printUsage(w io.Writer, fs *flag.FlagSet) {
	_, _ = fmt.Fprintf(w, "%s %s\nValidates OLM annotations on Kubernetes resources.\n\nUsage: %s [flags]\n", fs.Name(), currentVersion(), fs.Name())

	// Use the registered descriptions and show each pair of aliases once.
	option := func(short, name string) {
		f := fs.Lookup(name)
		value, description := flag.UnquoteUsage(f)
		label := "--" + name
		if short != "" {
			label = "-" + short + ", " + label
		}
		if value != "" {
			label += " " + value
		}
		_, _ = fmt.Fprintf(w, "  %-22s %s\n", label, description)
	}

	_, _ = fmt.Fprintln(w, "\nInput:")
	option("p", "path")
	option("e", "exclude")
	option("c", "config")
	option("", "timeout")
	_, _ = fmt.Fprintln(w, "\nRules:")
	option("a", "allow")
	option("s", "strict")
	option("l", "list-rules")
	_, _ = fmt.Fprintln(w, "\nOutput:")
	option("f", "format")
	option("o", "output")
	option("v", "version")
	option("h", "help")

	_, _ = fmt.Fprintln(w, `
Formats:
  text    Human-readable findings with file and line numbers (default)
  json    Summary counts and individual findings
  github  GitHub Actions annotations
  junit   JUnit XML for CI reports
  sarif   SARIF 2.1.0 report

Examples:
  olm-annotation-lint --path .
  olm-annotation-lint -p path1,path2 -f json
  olm-annotation-lint -s`)
}

func run(args []string, stdout, stderr io.Writer) int {
	var (
		path        string
		exclude     string
		allow       string
		strict      bool
		format      string
		configPath  string
		outputPath  string
		timeout     time.Duration
		showHelp    bool
		showVersion bool
		listRules   bool
	)

	fs := flag.NewFlagSet("olm-annotation-lint", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { printUsage(stderr, fs) }
	fs.BoolVar(&showHelp, "help", false, "Show help and exit")
	fs.BoolVar(&showHelp, "h", false, "Show help and exit (shorthand)")
	fs.StringVar(&path, "path", ".", "Comma-separated paths (default: .; - for stdin)")
	fs.StringVar(&path, "p", ".", "Path or comma-separated paths to scan (shorthand)")
	fs.StringVar(&exclude, "exclude", "", "Comma-separated paths to exclude")
	fs.StringVar(&exclude, "e", "", "Comma-separated paths to exclude (shorthand)")
	fs.StringVar(&allow, "allow", "", "Comma-separated annotation keys to allow")
	fs.StringVar(&allow, "a", "", "Comma-separated annotation keys to allow (shorthand)")
	fs.BoolVar(&strict, "strict", false, "Treat warnings as errors")
	fs.BoolVar(&strict, "s", false, "Treat warnings as errors (shorthand)")
	fs.StringVar(&format, "format", "text", "Report format (see Formats below)")
	fs.StringVar(&format, "f", "text", "Output format: text, json, github, junit, sarif (shorthand)")
	fs.StringVar(&configPath, "config", "", "Config file (default: .olm-lint.yaml)")
	fs.StringVar(&configPath, "c", "", "Path to config file (shorthand)")
	fs.StringVar(&outputPath, "output", "", "Write results to a file")
	fs.StringVar(&outputPath, "o", "", "Write results to a file (shorthand)")
	fs.DurationVar(&timeout, "timeout", 0, "Maximum duration (e.g. 30s, 5m); 0 means no timeout")
	fs.BoolVar(&showVersion, "version", false, "Print version and exit")
	fs.BoolVar(&showVersion, "v", false, "Print version and exit (shorthand)")
	fs.BoolVar(&listRules, "list-rules", false, "List all known OLM annotations and exit")
	fs.BoolVar(&listRules, "l", false, "List all known OLM annotations and exit (shorthand)")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	if showHelp {
		printUsage(stdout, fs)
		return 0
	}

	if showVersion {
		_, _ = fmt.Fprintln(stdout, currentVersion())
		return 0
	}

	if listRules {
		rules.PrintRules(stdout)
		return 0
	}

	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })

	var cfg *config
	var err error
	if configPath != "" {
		cfg, err = loadConfig(configPath)
	} else {
		cfg, err = discoverConfig()
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}

	paths := splitAndTrim(path)
	var excludePaths []string
	if exclude != "" {
		excludePaths = splitAndTrim(exclude)
	}
	var allowedAnnotations []string
	if allow != "" {
		allowedAnnotations = splitAndTrim(allow)
	}

	if cfg != nil {
		if !setFlags["path"] && !setFlags["p"] && len(cfg.Path) > 0 {
			paths = cfg.Path
		}
		if !setFlags["exclude"] && !setFlags["e"] && len(cfg.Exclude) > 0 {
			excludePaths = cfg.Exclude
		}
		if !setFlags["allow"] && !setFlags["a"] && len(cfg.Allow) > 0 {
			allowedAnnotations = cfg.Allow
		}
		if !setFlags["strict"] && !setFlags["s"] && cfg.Strict != nil {
			strict = *cfg.Strict
		}
		if !setFlags["format"] && !setFlags["f"] && cfg.Format != "" {
			format = cfg.Format
		}
	}

	ruleConfigs, err := ruleConfigsFrom(cfg)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}

	ctx := context.Background()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	violations, err := linter.Run(ctx, linter.Options{
		Paths:              paths,
		Exclude:            excludePaths,
		AllowedAnnotations: allowedAnnotations,
		Rules:              ruleConfigs,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}

	outputFormat, err := reporter.ParseFormat(format)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}

	reportWriter := stdout
	if outputPath != "" {
		f, err := os.OpenFile(outputPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // output path is user-specified CLI input
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error: cannot write output file %s: %v\n", outputPath, err)
			return 2
		}
		defer func() { _ = f.Close() }()
		reportWriter = f
	}

	if len(violations) > 0 || outputPath != "" {
		reporter.Report(reportWriter, violations, outputFormat, currentVersion())
	}

	var errorCount, warningCount int
	for _, v := range violations {
		switch v.Severity {
		case rules.SeverityError:
			errorCount++
		case rules.SeverityWarning:
			warningCount++
		}
	}

	hasErrors := reporter.HasErrors(violations, strict)

	if ghOutput := os.Getenv("GITHUB_OUTPUT"); ghOutput != "" {
		writeGitHubOutputs(ghOutput, errorCount, warningCount, len(violations), hasErrors)
	}

	if hasErrors {
		_, _ = fmt.Fprintf(stderr, "\nFound %d error(s) and %d warning(s)\n", errorCount, warningCount)
		return 1
	}

	if warningCount > 0 {
		_, _ = fmt.Fprintf(stderr, "\nFound %d warning(s)\n", warningCount)
	}

	return 0
}

func writeGitHubOutputs(path string, errors, warnings, total int, hasErrors bool) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644) //nolint:gosec // GITHUB_OUTPUT path is set by the Actions runner
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Warning: cannot write GitHub outputs: %v\n", err)
		return
	}
	defer func() { _ = f.Close() }()

	_, _ = fmt.Fprintf(f, "error-count=%d\n", errors)
	_, _ = fmt.Fprintf(f, "warning-count=%d\n", warnings)
	_, _ = fmt.Fprintf(f, "total-count=%d\n", total)
	_, _ = fmt.Fprintf(f, "has-errors=%t\n", hasErrors)
}
