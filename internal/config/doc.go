// Package config parses and merges layered JSONC configuration files
// (~/.cobo/config.json, project .cobo/config.json, local overrides, COBO_*
// environment variables, and CLI flags) with untrusted-workspace sanitization.
package config
