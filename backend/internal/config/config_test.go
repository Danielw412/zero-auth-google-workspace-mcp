package config

import (
	"strings"
	"testing"
)

func env(kv ...string) func(string) string {
	m := map[string]string{"SYNC_SECRET": strings.Repeat("s", 40), "API_SECRET": strings.Repeat("a", 40)}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) string { return m[k] }
}

func TestServicesAndTier(t *testing.T) {
	c, err := Load(env())
	if err != nil || c.EnabledServices != nil || c.ToolTier != "complete" {
		t.Fatalf("defaults: %v %+v", err, c.EnabledServices)
	}
	c, err = Load(env("ENABLED_SERVICES", " Gmail, drive ,gmail", "TOOL_TIER", "Core"))
	if err != nil || strings.Join(c.EnabledServices, ",") != "gmail,drive" || c.ToolTier != "core" {
		t.Fatalf("list: %v %v %q", err, c.EnabledServices, c.ToolTier)
	}
	c, err = Load(env("ENABLED_SERVICES", "gmail,all"))
	if err != nil || c.EnabledServices != nil {
		t.Fatalf("all: %v %v", err, c.EnabledServices)
	}
	if _, err := Load(env("ENABLED_SERVICES", " , ")); err == nil {
		t.Fatal("empty list accepted")
	}
	if _, err := Load(env("TOOL_TIER", "most")); err == nil {
		t.Fatal("bad tier accepted")
	}
}
