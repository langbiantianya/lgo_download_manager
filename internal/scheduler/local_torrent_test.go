// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"bytes"
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

func localFileURL(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

func TestAddInfersLocalTorrentProtocol(t *testing.T) {
	path, _ := makeMultiFileTorrent(t)
	renamed := filepath.Join(filepath.Dir(path), "My Seed.torrent")
	if err := os.Rename(path, renamed); err != nil {
		t.Fatal(err)
	}
	fileURL := localFileURL(renamed)

	for _, source := range []string{renamed, fileURL} {
		dir := t.TempDir()
		st, err := store.Open(filepath.Join(dir, "lgdm.db"))
		if err != nil {
			t.Fatal(err)
		}
		sch := New(st)
		tk, err := sch.Add(AddTaskInput{
			URL:      source,
			SavePath: filepath.Join(dir, "task"),
		})
		if err != nil {
			st.Close()
			t.Fatalf("Add(%q): %v", source, err)
		}
		if tk.Protocol != string(protocol.ProtoBT) {
			t.Errorf("Add(%q) protocol = %q, want BT", source, tk.Protocol)
		}
		if !IsBittorrentTask(tk) {
			t.Errorf("Add(%q) task should be treated as BT", source)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPreviewBTFilesFileURLWithSpace(t *testing.T) {
	path, _ := makeMultiFileTorrent(t)
	renamed := filepath.Join(filepath.Dir(path), "My Seed.torrent")
	if err := os.Rename(path, renamed); err != nil {
		t.Fatal(err)
	}
	source := localFileURL(renamed)

	name, files, err := (&Scheduler{}).PreviewBTFiles(context.Background(), source)
	if err != nil {
		t.Fatalf("PreviewBTFiles(%q): %v", source, err)
	}
	if name != "multi-seed" {
		t.Errorf("name = %q, want multi-seed", name)
	}
	if len(files) != 2 {
		t.Fatalf("files = %+v, want 2 entries", files)
	}
}

func TestLocalTorrentStartWithoutProtocol(t *testing.T) {
	for _, tc := range []struct {
		name   string
		asFile bool
	}{
		{name: "local path"},
		{name: "file URL", asFile: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, torrentPath, st, sch, dir, cleanup := newBTRestoreFixture(t, 1<<20, 64<<10, 0)
			defer cleanup()

			source := torrentPath
			if tc.asFile {
				source = localFileURL(torrentPath)
			}
			taskDir := filepath.Join(dir, "task")
			tk, err := sch.Add(AddTaskInput{URL: source, SavePath: taskDir})
			if err != nil {
				t.Fatalf("Add: %v", err)
			}
			if tk.Protocol != string(protocol.ProtoBT) {
				t.Fatalf("protocol = %q, want BT", tk.Protocol)
			}
			if err := sch.Start(tk.ID); err != nil {
				t.Fatalf("Start: %v", err)
			}
			waitFor(t, 20*time.Second, func() bool {
				cur, err := st.GetTask(tk.ID)
				return err == nil && (cur.Status == store.TaskStatus.Completed || cur.Status == store.TaskStatus.Failed)
			})
			final, err := st.GetTask(tk.ID)
			if err != nil {
				t.Fatal(err)
			}
			if final.Status != store.TaskStatus.Completed {
				t.Fatalf("status = %s, err = %s", final.Status, final.ErrorMessage)
			}
			got, err := os.ReadFile(filepath.Join(taskDir, "resume.bin"))
			if err != nil {
				t.Fatalf("read downloaded file: %v", err)
			}
			if len(got) != len(payload) {
				t.Fatalf("downloaded size = %d, want %d", len(got), len(payload))
			}
			if !bytes.Equal(got, payload) {
				t.Fatal("downloaded content differs from source payload")
			}
		})
	}
}
