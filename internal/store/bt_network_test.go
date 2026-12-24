// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package store

import (
	"path/filepath"
	"testing"
)

func TestSettingsBTNetworkDefaultsAndRoundTrip(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 首次读取会插入占位行；第二次读取才会拿到列默认值。
	if _, err := s.LoadSettings(); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.BTEncryption != DefaultBTEncryption || !got.BTHTTPTracker || !got.BTUDPTracker ||
		got.BTIPv6Mode != DefaultBTIPv6Mode || !got.BTLocalDiscovery || !got.BTUTP || !got.BTUPnP {
		t.Fatalf("defaults = enc:%q http:%v udp:%v ipv6:%q lsd:%v utp:%v upnp:%v",
			got.BTEncryption, got.BTHTTPTracker, got.BTUDPTracker,
			got.BTIPv6Mode, got.BTLocalDiscovery, got.BTUTP, got.BTUPnP)
	}

	got.BTEncryption = BTEncryptionRequired
	got.BTHTTPTracker = false
	got.BTUDPTracker = false
	got.BTIPv6Mode = BTIPv4Only
	got.BTLocalDiscovery = false
	got.BTUTP = false
	got.BTUPnP = false
	if err := s.SaveSettings(got); err != nil {
		t.Fatal(err)
	}
	reloaded, err := s.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.BTEncryption != BTEncryptionRequired || reloaded.BTHTTPTracker ||
		reloaded.BTUDPTracker || reloaded.BTIPv6Mode != BTIPv4Only ||
		reloaded.BTLocalDiscovery || reloaded.BTUTP || reloaded.BTUPnP {
		t.Fatalf("roundtrip = enc:%q http:%v udp:%v ipv6:%q lsd:%v utp:%v upnp:%v",
			reloaded.BTEncryption, reloaded.BTHTTPTracker, reloaded.BTUDPTracker,
			reloaded.BTIPv6Mode, reloaded.BTLocalDiscovery, reloaded.BTUTP, reloaded.BTUPnP)
	}
}
