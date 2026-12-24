// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package bittorrent

import (
	"reflect"
	"testing"

	"github.com/anacrolix/torrent"
)

func TestApplyNetworkSecurityConfigEncryption(t *testing.T) {
	cases := []struct {
		mode             string
		wantPreferred    bool
		wantRequireEqual bool
	}{
		{"", true, false},
		{"preferred", true, false},
		{"REQUIRED", true, true},
		{"required", true, true},
		{"disabled", false, true},
	}
	for _, tc := range cases {
		t.Run("mode="+tc.mode, func(t *testing.T) {
			tcCfg := torrent.NewDefaultClientConfig()
			applyNetworkSecurityConfig(tcCfg, Config{Encryption: tc.mode})
			if tcCfg.HeaderObfuscationPolicy.Preferred != tc.wantPreferred ||
				tcCfg.HeaderObfuscationPolicy.RequirePreferred != tc.wantRequireEqual {
				t.Fatalf("policy = %+v, want preferred=%v require=%v",
					tcCfg.HeaderObfuscationPolicy, tc.wantPreferred, tc.wantRequireEqual)
			}
		})
	}
}

func TestApplyNetworkSecurityConfigIPv6LSDAndUTP(t *testing.T) {
	tcCfg := torrent.NewDefaultClientConfig()
	applyNetworkSecurityConfig(tcCfg, Config{})
	if tcCfg.DisableIPv4 || tcCfg.DisableIPv6 || tcCfg.DisableUTP {
		t.Fatalf("zero config should keep dual-stack + uTP: %+v", tcCfg)
	}
	if tcCfg.LocalServiceDiscovery == nil || !tcCfg.LocalServiceDiscovery.Ip6 {
		t.Fatalf("LSD should default on with IPv6 multicast: %+v", tcCfg.LocalServiceDiscovery)
	}

	tcCfg = torrent.NewDefaultClientConfig()
	applyNetworkSecurityConfig(tcCfg, Config{IPv6Mode: "ipv4"})
	if !tcCfg.DisableIPv6 || tcCfg.DisableIPv4 {
		t.Fatalf("ipv4 mode: DisableIPv6=%v DisableIPv4=%v", tcCfg.DisableIPv6, tcCfg.DisableIPv4)
	}
	if tcCfg.LocalServiceDiscovery == nil || tcCfg.LocalServiceDiscovery.Ip6 {
		t.Fatalf("ipv4 mode should disable LSD IPv6 multicast: %+v", tcCfg.LocalServiceDiscovery)
	}

	tcCfg = torrent.NewDefaultClientConfig()
	applyNetworkSecurityConfig(tcCfg, Config{IPv6Mode: "ipv6", DisableLSD: true, DisableUTP: true})
	if !tcCfg.DisableIPv4 || tcCfg.DisableIPv6 {
		t.Fatalf("ipv6 mode: DisableIPv4=%v DisableIPv6=%v", tcCfg.DisableIPv4, tcCfg.DisableIPv6)
	}
	if !tcCfg.DisableUTP {
		t.Fatal("DisableUTP should be applied")
	}
	if tcCfg.LocalServiceDiscovery != nil {
		t.Fatal("DisableLSD should leave LSD nil")
	}
}

func TestApplyNetworkSecurityConfigUPnP(t *testing.T) {
	tcCfg := torrent.NewDefaultClientConfig()
	applyNetworkSecurityConfig(tcCfg, Config{})
	if !tcCfg.NoDefaultPortForwarding {
		t.Fatal("zero config should disable default port forwarding")
	}
	tcCfg = torrent.NewDefaultClientConfig()
	applyNetworkSecurityConfig(tcCfg, Config{EnableUPnP: true})
	if tcCfg.NoDefaultPortForwarding {
		t.Fatal("EnableUPnP should allow default port forwarding")
	}
}

func TestFilterTrackerListAndTiers(t *testing.T) {
	input := []string{
		"http://h.example/announce",
		"https://hs.example/announce",
		"udp://u.example:1337/announce",
		"udp6://u6.example:1337/announce",
		"wss://w.example/announce",
	}
	cases := []struct {
		name                string
		allowHTTP, allowUDP bool
		wantLen             int
	}{
		{"both allowed", true, true, 5},
		{"no http", false, true, 3},
		{"no udp", true, false, 3},
		{"neither", false, false, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := filterTrackerList(input, tc.allowHTTP, tc.allowUDP)
			if len(got) != tc.wantLen {
				t.Fatalf("len = %d (%v), want %d", len(got), got, tc.wantLen)
			}
			if !tc.allowHTTP {
				for _, tr := range got {
					if trackerSchemeAllowed(tr, true, true) && (len(tr) >= 4 && (tr[:4] == "http" || len(tr) >= 5 && tr[:5] == "https")) {
						t.Fatalf("HTTP tracker leaked despite disable: %q", tr)
					}
				}
			}
			if !tc.allowUDP {
				for _, tr := range got {
					if len(tr) >= 3 && tr[:3] == "udp" {
						t.Fatalf("UDP tracker leaked despite disable: %q", tr)
					}
				}
			}
		})
	}

	tiers := [][]string{
		{"http://a.example/announce", "udp://b.example:1337/announce"},
		{"http://c.example/announce"},
		{"udp://d.example:1337/announce"},
	}
	got := filterTrackerTiers(tiers, true, false)
	want := [][]string{
		{"http://a.example/announce"},
		{"http://c.example/announce"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("filterTrackerTiers = %v, want %v", got, want)
	}
	if got := filterTrackerTiers(tiers, true, true); !reflect.DeepEqual(got, tiers) {
		t.Fatalf("both allowed should preserve tiers: %v", got)
	}
}

func TestRequiresRestartDetectsNetworkOptions(t *testing.T) {
	base := Config{}
	mutations := []Config{
		{Encryption: "required"},
		{DisableHTTPTracker: true},
		{DisableUDPTracker: true},
		{IPv6Mode: "ipv4"},
		{DisableLSD: true},
		{DisableUTP: true},
		{EnableUPnP: true},
	}
	for i, m := range mutations {
		if !requiresRestart(base, m) {
			t.Errorf("mutation %d (%+v) should require restart", i, m)
		}
	}
	if requiresRestart(base, base) {
		t.Error("identical config should not require restart")
	}
}
