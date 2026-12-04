package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultAddress           = ":8080"
	defaultDatabasePath      = "error-tracer.db"
	defaultSQLiteConnections = 4
	defaultMaxEventsPerIssue = 100
	defaultRatePerMinute     = 120
	defaultRateBurst         = 30
	defaultShutdownTimeout   = 10 * time.Second
	defaultRetentionDays     = 90
	maxRetentionDays         = 3650
	maxIssueLimit            = 10_000_000
)

// Config contains process-level settings for the Error-Tracer service.
type Config struct {
	Address                  string
	DatabasePath             string
	SQLiteMaxOpenConnections int
	MaxEventsPerIssue        int
	ShutdownTimeout          time.Duration
	ProjectID                string
	IngestKey                string
	AdminToken               string
	PreviousAdminToken       string
	AllowedOrigins           []string
	RatePerMinute            int
	RateBurst                int
	MetricsEnabled           bool
	DemoMode                 bool
	RetentionDays            int
	MaxIssues                int
	SDKCrossOrigin           bool
}

// FromEnvironment loads configuration without mutating process state.
func FromEnvironment() (Config, error) {
	address := strings.TrimSpace(os.Getenv("ERROR_TRACER_ADDRESS"))
	if address == "" {
		address = defaultAddress
	}
	databasePath := DatabasePathFromEnvironment()
	sqliteConnections, err := positiveInteger(
		"ERROR_TRACER_SQLITE_MAX_OPEN_CONNECTIONS", defaultSQLiteConnections, 32,
	)
	if err != nil {
		return Config{}, err
	}
	maxEventsPerIssue, err := positiveInteger(
		"ERROR_TRACER_MAX_EVENTS_PER_ISSUE", defaultMaxEventsPerIssue, 1000,
	)
	if err != nil {
		return Config{}, err
	}
	projectID := strings.TrimSpace(os.Getenv("ERROR_TRACER_PROJECT_ID"))
	if projectID == "" {
		projectID = "default"
	}
	ingestKey := strings.TrimSpace(os.Getenv("ERROR_TRACER_INGEST_KEY"))
	if len(ingestKey) < 16 {
		return Config{}, errors.New("ERROR_TRACER_INGEST_KEY must contain at least 16 bytes")
	}
	adminToken := strings.TrimSpace(os.Getenv("ERROR_TRACER_ADMIN_TOKEN"))
	if len(adminToken) < 24 || !isPrintableASCII(adminToken) {
		return Config{}, errors.New("ERROR_TRACER_ADMIN_TOKEN must contain at least 24 visible ASCII characters")
	}
	previousAdminToken := strings.TrimSpace(os.Getenv("ERROR_TRACER_ADMIN_TOKEN_PREVIOUS"))
	if previousAdminToken != "" && (len(previousAdminToken) < 24 || !isPrintableASCII(previousAdminToken)) {
		return Config{}, errors.New("ERROR_TRACER_ADMIN_TOKEN_PREVIOUS must be empty or contain at least 24 visible ASCII characters")
	}
	if previousAdminToken != "" && previousAdminToken == adminToken {
		return Config{}, errors.New("ERROR_TRACER_ADMIN_TOKEN_PREVIOUS must differ from ERROR_TRACER_ADMIN_TOKEN")
	}
	allowedOrigins, err := parseOrigins(os.Getenv("ERROR_TRACER_ALLOWED_ORIGINS"))
	if err != nil {
		return Config{}, err
	}
	ratePerMinute, err := positiveInteger("ERROR_TRACER_RATE_PER_MINUTE", defaultRatePerMinute, 60_000)
	if err != nil {
		return Config{}, err
	}
	rateBurst, err := positiveInteger("ERROR_TRACER_RATE_BURST", defaultRateBurst, 10_000)
	if err != nil {
		return Config{}, err
	}
	metricsEnabled, err := strictBoolean("ERROR_TRACER_METRICS_ENABLED", false)
	if err != nil {
		return Config{}, err
	}
	demoMode, err := strictBoolean("ERROR_TRACER_DEMO_MODE", false)
	if err != nil {
		return Config{}, err
	}
	retentionDays, err := nonNegativeInteger(
		"ERROR_TRACER_RETENTION_DAYS", defaultRetentionDays, maxRetentionDays,
	)
	if err != nil {
		return Config{}, err
	}
	maxIssues, err := nonNegativeInteger("ERROR_TRACER_MAX_ISSUES", 0, maxIssueLimit)
	if err != nil {
		return Config{}, err
	}
	sdkCrossOrigin, err := strictBoolean("ERROR_TRACER_SDK_CORS_ENABLED", false)
	if err != nil {
		return Config{}, err
	}

	return Config{
		Address:                  address,
		DatabasePath:             databasePath,
		SQLiteMaxOpenConnections: sqliteConnections,
		MaxEventsPerIssue:        maxEventsPerIssue,
		ShutdownTimeout:          defaultShutdownTimeout,
		ProjectID:                projectID,
		IngestKey:                ingestKey,
		AdminToken:               adminToken,
		PreviousAdminToken:       previousAdminToken,
		AllowedOrigins:           allowedOrigins,
		RatePerMinute:            ratePerMinute,
		RateBurst:                rateBurst,
		MetricsEnabled:           metricsEnabled,
		DemoMode:                 demoMode,
		RetentionDays:            retentionDays,
		MaxIssues:                maxIssues,
		SDKCrossOrigin:           sdkCrossOrigin,
	}, nil
}

func isPrintableASCII(value string) bool {
	for index := 0; index < len(value); index++ {
		if value[index] < 0x21 || value[index] > 0x7e {
			return false
		}
	}
	return true
}

// DatabasePathFromEnvironment returns the configured SQLite path without
// requiring service credentials. Maintenance commands therefore do not need
// ingestion or administration secrets.
func DatabasePathFromEnvironment() string {
	databasePath := strings.TrimSpace(os.Getenv("ERROR_TRACER_DATABASE_PATH"))
	if databasePath == "" {
		return defaultDatabasePath
	}
	return databasePath
}

func strictBoolean(name string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	switch strings.ToLower(raw) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, fmt.Errorf("%s must be true or false", name)
	}
}

func positiveInteger(name string, fallback, maximum int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > maximum {
		return 0, fmt.Errorf("%s must be an integer between 1 and %d", name, maximum)
	}
	return value, nil
}

func nonNegativeInteger(name string, fallback, maximum int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 || value > maximum {
		return 0, fmt.Errorf("%s must be an integer between 0 and %d", name, maximum)
	}
	return value, nil
}

// isMatchableHostname reports whether hostname can ever equal the host of a
// browser Origin header. Browsers send an exact, already-punycoded host, so a
// wildcard, an empty host, or a non-ASCII label is accepted by url.Parse but
// silently disables every origin it was meant to allow.
func isMatchableHostname(hostname string) bool {
	if hostname == "" {
		return false
	}
	for index := 0; index < len(hostname); index++ {
		character := hostname[index]
		switch {
		case character >= 'a' && character <= 'z':
		case character >= '0' && character <= '9':
		case character == '-' || character == '.' || character == ':' || character == '_':
		default:
			return false
		}
	}
	return true
}

func parseOrigins(value string) ([]string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}

	origins := make([]string, 0, strings.Count(value, ",")+1)
	seen := make(map[string]struct{})
	for _, raw := range strings.Split(value, ",") {
		origin, err := parseOrigin(raw)
		if err != nil {
			return nil, err
		}
		if _, exists := seen[origin]; exists {
			continue
		}
		seen[origin] = struct{}{}
		origins = append(origins, origin)
	}
	return origins, nil
}

func parseOrigin(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("ERROR_TRACER_ALLOWED_ORIGINS contains invalid origin %q", raw)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("ERROR_TRACER_ALLOWED_ORIGINS origin %q must use http or https", raw)
	}
	if parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("ERROR_TRACER_ALLOWED_ORIGINS value %q must not contain credentials, a path, query, or fragment", raw)
	}
	hostname := strings.ToLower(parsed.Hostname())
	if !isMatchableHostname(hostname) {
		return "", fmt.Errorf(
			"ERROR_TRACER_ALLOWED_ORIGINS origin %q must name an exact host; "+
				"wildcards and non-ASCII host names never match a browser Origin header", raw,
		)
	}
	return originAddress(parsed, raw, scheme, hostname)
}

func originAddress(parsed *url.URL, raw, scheme, hostname string) (string, error) {
	port := parsed.Port()
	if port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return "", fmt.Errorf(
				"ERROR_TRACER_ALLOWED_ORIGINS origin %q has an invalid port", raw,
			)
		}
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	host := hostname
	if port != "" {
		host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	return scheme + "://" + host, nil
}
