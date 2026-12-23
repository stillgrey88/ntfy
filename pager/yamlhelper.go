package main

import "gopkg.in/yaml.v2"

// yamlUnmarshal is a small indirection so status.go can parse the config file
func yamlUnmarshal(b []byte, v any) error {
	return yaml.Unmarshal(b, v)
}
