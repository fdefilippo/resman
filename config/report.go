/*
 * Copyright (C) 2026 Francesco Defilippo
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 */

package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	minReportBindPort = 1024
	maxReportBindPort = 65535
)

// ReportConfig is a detached copy of the settings that the daemon hands to the
// out-of-process node report.
type ReportConfig struct {
	AllowedGroups     []string // Sorted and unique; empty disables the report.
	BindHost          string
	BindPort          int
	CertFile, KeyFile string
}

// ReportConfig returns the node report settings copied under the configuration lock.
func (cfg *Config) ReportConfig() ReportConfig {
	cfg.mu.RLock()
	defer cfg.mu.RUnlock()
	// A preserved 1.44 configuration may still spell out the former defaults.
	// Package setup copies that pair without modifying the configuration file.
	cert, key := cfg.ReportTLSCertFile, cfg.ReportTLSKeyFile
	if cert == "/etc/resman-report/tls/server.crt" {
		cert = "/etc/resman/report/tls/server.crt"
	}
	if key == "/etc/resman-report/tls/server.key" {
		key = "/etc/resman/report/tls/server.key"
	}
	return ReportConfig{
		AllowedGroups: slices.Clone(cfg.ReportAllowedGroups),
		BindHost:      cfg.ReportBindHost,
		BindPort:      cfg.ReportBindPort,
		CertFile:      cert,
		KeyFile:       key,
	}
}

func setReportGroups(cfg *Config, value string) error {
	groups, err := parseReportGroups(value)
	if err != nil {
		return err
	}
	cfg.ReportAllowedGroups = groups
	return nil
}

// parseReportGroups splits a comma-separated list of exact group names. Names
// are not resolved: a directory service may be unavailable while the daemon
// starts, and an unknown name grants nothing.
func parseReportGroups(value string) ([]string, error) {
	const key = "REPORT_ALLOWED_GROUPS"
	if strings.Trim(value, " ") == "" {
		return nil, nil
	}
	var groups []string
	for _, raw := range strings.Split(value, ",") {
		group := strings.Trim(raw, " ")
		if group == "" {
			return nil, fmt.Errorf("%s contains an empty group name", key)
		}
		if !utf8.ValidString(group) || strings.ContainsFunc(group, forbiddenInGroupName) {
			return nil, fmt.Errorf("%s entry %q must be a group name without ':', '/', control characters or whitespace other than interior spaces", key, group)
		}
		groups = append(groups, group)
	}
	slices.Sort(groups)
	return slices.Compact(groups), nil
}

func forbiddenInGroupName(char rune) bool {
	return char == ':' || char == '/' || unicode.IsControl(char) || (char != ' ' && unicode.IsSpace(char))
}

func validateReportConfig(cfg *Config) []string {
	var errors []string
	// An empty host would listen on every interface without saying so.
	if strings.TrimSpace(cfg.ReportBindHost) == "" {
		errors = append(errors, "REPORT_BIND_HOST must name a listener address")
	}
	if cfg.ReportBindPort < minReportBindPort || cfg.ReportBindPort > maxReportBindPort {
		errors = append(errors, fmt.Sprintf("REPORT_BIND_PORT must be between %d and %d", minReportBindPort, maxReportBindPort))
	}
	if !isAbsoluteCleanPath(cfg.ReportTLSCertFile) {
		errors = append(errors, "REPORT_TLS_CERT_FILE must be an absolute clean path")
	}
	if !isAbsoluteCleanPath(cfg.ReportTLSKeyFile) {
		errors = append(errors, "REPORT_TLS_KEY_FILE must be an absolute clean path")
	}
	return errors
}

func isAbsoluteCleanPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path
}
