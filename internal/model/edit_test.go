package model

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func sample() *Flake {
	return &Flake{Name: "demo", Units: []*Unit{
		{Kind: NixOS, Name: "laptop", Homes: []string{"kim"}, Imports: []string{"self#base"}, Packages: []string{"git", "self#tool"}},
		{Kind: Home, Name: "kim"},
		{Kind: Module, Name: "base", Module: &ModuleSpec{Target: NixOS}},
		{Kind: Package, Name: "tool", Package: &PackageSpec{Builder: "script", Script: "echo"}},
	}}
}

func TestApply(t *testing.T) {
	f := sample()
	before, _ := json.Marshal(f)
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	next, log, err := f.Apply([]Change{
		{Do: "set_option", Unit: "laptop", Path: "services.nginx.enable", Value: raw("true"), Comment: "Web server"},
		{Do: "set_option", Unit: "nixos/laptop", Path: `services.nginx.virtualHosts."a.b".root`, Value: raw(`{"$nix":"./x"}`), Priority: "force"},
		{Do: "add_packages", Unit: "laptop", Names: []string{"git", "vim"}},
		{Do: "remove_packages", Unit: "laptop", Names: []string{"git"}},
		{Do: "write_file", Unit: "laptop", Path: "/etc/motd", Content: "hi"},
		{Do: "write_file", Unit: "flake", Path: "./x.nix", Content: "{ }"},
		{Do: "patch_unit", Unit: "laptop", Patch: raw(`{"description":"mine","disk":{"devices":["/dev/sda"],"encrypt":true}}`)},
		{Do: "patch_unit", Unit: "laptop", Patch: raw(`{"disk":{"encrypt":null}}`)},
		{Do: "patch_flake", Patch: raw(`{"channel":"nixos-unstable","allow_unfree":true}`)},
		{Do: "add_input", Name: "foo", URL: "github:a/b", Follows: []string{"nixpkgs"}},
		{Do: "rename_unit", Unit: "home/kim", Name: "sam"},
		{Do: "rename_unit", Unit: "package/tool", Name: "gadget"},
		{Do: "remove_unit", Unit: "module/base"},
		{Do: "add_unit", New: &Unit{Kind: Shell, Name: "default", Packages: []string{"go"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(log) != 14 {
		t.Errorf("%d log lines: %v", len(log), log)
	}
	if after, _ := json.Marshal(f); string(after) != string(before) {
		t.Error("the original flake was modified")
	}
	u := next.Unit(NixOS, "laptop")
	if !u.Enabled("services.nginx.enable") || u.Option(`services.nginx.virtualHosts."a.b".root`).Priority != "force" {
		t.Errorf("options: %+v", u.Options)
	}
	if !slices.Equal(u.Packages, []string{"self#gadget", "vim"}) || !slices.Equal(u.Homes, []string{"sam"}) || len(u.Imports) != 0 {
		t.Errorf("references were not updated: %v %v %v", u.Packages, u.Homes, u.Imports)
	}
	if u.Disk == nil || u.Disk.Encrypt || u.Disk.Devices[0] != "/dev/sda" || u.Description != "mine" {
		t.Errorf("patch: %+v", u.Disk)
	}
	if !next.AllowUnfree || next.Files[0].Path != "x.nix" || next.Inputs[0].Follows["nixpkgs"] != "nixpkgs" {
		t.Errorf("flake: %+v", next)
	}
}

func TestApplyRejects(t *testing.T) {
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	for name, c := range map[string]Change{
		"unknown action":       {Do: "explode"},
		"unknown unit":         {Do: "set_option", Unit: "nope", Path: "a", Value: raw("1")},
		"ambiguous unit":       {Do: "set_option", Path: "a", Value: raw("1")},
		"no value":             {Do: "set_option", Unit: "laptop", Path: "a.b"},
		"bad code":             {Do: "set_option", Unit: "laptop", Path: "a.b", Value: raw(`{"$nix":"1; }"}`)},
		"placeholder":          {Do: "set_option", Unit: "laptop", Path: "users.users.<name>.shell", Value: raw("1")},
		"bad priority":         {Do: "set_option", Unit: "laptop", Path: "a.b", Value: raw("1"), Priority: "high"},
		"missing option":       {Do: "unset_option", Unit: "laptop", Path: "a.b"},
		"missing package":      {Do: "remove_packages", Unit: "laptop", Names: []string{"emacs"}},
		"code as package":      {Do: "add_packages", Unit: "laptop", Names: []string{"git ]; x = ["}},
		"typo in patch":        {Do: "patch_unit", Unit: "laptop", Patch: raw(`{"descripton":"x"}`)},
		"kind change":          {Do: "patch_unit", Unit: "laptop", Patch: raw(`{"kind":"home"}`)},
		"patch not an object":  {Do: "patch_flake", Patch: raw(`[]`)},
		"escaping file":        {Do: "write_file", Unit: "flake", Path: "../x"},
		"git internals":        {Do: "write_file", Unit: "flake", Path: ".git/config"},
		"relative target":      {Do: "write_file", Unit: "laptop", Path: "etc/motd"},
		"file in a package":    {Do: "write_file", Unit: "tool", Path: "/etc/motd"},
		"duplicate unit":       {Do: "add_unit", New: &Unit{Kind: Home, Name: "kim"}},
		"duplicate after name": {Do: "rename_unit", Unit: "home/kim", Name: ""},
		"input without url":    {Do: "add_input", Name: "x"},
	} {
		if _, _, err := sample().Apply([]Change{c}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	_, _, err := sample().Apply([]Change{{Do: "add_packages", Unit: "laptop", Names: []string{"vim"}}, {Do: "explode"}})
	if err == nil || !strings.HasPrefix(err.Error(), "change 2 (explode)") {
		t.Errorf("the failing change should be named: %v", err)
	}
}

func TestNestedOptions(t *testing.T) {
	u := &Unit{Kind: NixOS, Name: "x"}
	u.Set("services.nginx", map[string]any{"enable": true, "virtualHosts": map[string]any{"a.b": map[string]any{"forceSSL": true}}})
	// Values inside of a set change in place.
	u.Set("services.nginx.enable", false)
	u.Set(`services.nginx.virtualHosts."a.b".forceSSL`, false)
	if got := string(u.Option("services.nginx").Value); len(u.Options) != 1 || got != `{"enable":false,"virtualHosts":{"a.b":{"forceSSL":false}}}` {
		t.Errorf("%d options, %s", len(u.Options), got)
	}
	// What the set does not mention becomes an option of its own.
	u.Set("services.nginx.recommendedTlsSettings", true)
	if len(u.Options) != 2 {
		t.Errorf("got %+v", u.Options)
	}
	// Assigning the set again wins over the parts it mentions.
	u.Set("services.nginx.user", "www")
	u.Set("services.nginx", map[string]any{"user": "nginx"})
	if len(u.Options) != 2 || u.Option("services.nginx.user") != nil {
		t.Errorf("got %+v", u.Options)
	}
	if !u.Unset("services.nginx.user") || string(u.Option("services.nginx").Value) != "{}" || u.Unset("services.nginx.user") {
		t.Errorf("got %+v", u.Options)
	}
}
