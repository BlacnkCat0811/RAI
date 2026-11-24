package config

import (
	"errors"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// DatabaseURL accepts a mounted secret without exposing it in command arguments.
func DatabaseURL() (string, error) {
	value, path := os.Getenv("RAI_DATABASE_URL"), os.Getenv("RAI_DATABASE_URL_FILE")
	if value != "" && path != "" {
		return "", errors.New("configure one database URL source")
	}
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", errors.New("database secret unavailable")
		}
		value = strings.TrimSpace(string(b))
	}
	if value == "" {
		return "", errors.New("database URL is required")
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() == "" || u.User == nil || u.User.Username() == "" || strings.Trim(u.Path, "/") == "" {
		return "", errors.New("database URL must specify PostgreSQL host, user and database")
	}
	return value, nil
}

// ListenAddr validates the address before opening any network listener.
func ListenAddr() (string, error) {
	addr := os.Getenv("RAI_LISTEN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", errors.New("invalid HTTP listen address")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", errors.New("invalid HTTP listen port")
	}
	return addr, nil
}

// DeviceToken is the optional fixed collector token. It survives database
// rebuilds and new datasets: the API maps it to whichever dataset is active.
// An empty result means only enrolled per-device tokens authenticate.
func DeviceToken() (string, error) {
	value, path := os.Getenv("RAI_DEVICE_TOKEN"), os.Getenv("RAI_DEVICE_TOKEN_FILE")
	if value != "" && path != "" {
		return "", errors.New("configure one device token source")
	}
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", errors.New("device token secret unavailable")
		}
		value = string(b)
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	// The bearer header guard accepts 43..249 token characters.
	if len(value) < 43 || len(value) > 249 || strings.ContainsAny(value, " \t\r\n") {
		return "", errors.New("device token must be 43-249 characters without whitespace")
	}
	return value, nil
}
