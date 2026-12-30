package core

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDownloadSubtitlesFetchesVTTPlaylistAndSRT(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "sid=abc" || r.Header.Get("User-Agent") != "SiteUA/1.0" || r.Header.Get("Referer") != "https://site.example/watch" {
			http.Error(w, "credentials", http.StatusForbidden)
			return
		}
		if r.Header.Get("X-Subtitle-Token") != "secret" {
			http.Error(w, "token", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/subs/zh.vtt":
			_, _ = io.WriteString(w, "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\n简体\n")
		case "/subs/zh.m3u8":
			if r.URL.Query().Get("token") != "abc" {
				http.Error(w, "query", http.StatusForbidden)
				return
			}
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4,\npart1.vtt\n#EXTINF:4,\npart2.vtt\n#EXT-X-ENDLIST\n")
		case "/subs/part1.vtt":
			if r.URL.Query().Get("token") != "abc" {
				http.Error(w, "query", http.StatusForbidden)
				return
			}
			_, _ = io.WriteString(w, "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\n第一句\n")
		case "/subs/part2.vtt":
			if r.URL.Query().Get("token") != "abc" {
				http.Error(w, "query", http.StatusForbidden)
				return
			}
			_, _ = io.WriteString(w, "WEBVTT\n\n00:00:05.000 --> 00:00:06.000\n第二句\n")
		case "/subs/en.srt":
			_, _ = io.WriteString(w, "1\n00:00:01,000 --> 00:00:02,000\nEnglish\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	manager := &nativeDownloads{root: t.TempDir(), engine: &nativeEngine{downloader: &Downloader{client: upstream.Client()}}}
	job := nativeDownloadJob{ID: "job1", Drama: LibraryDrama{ID: "subtest:1", Source: "subtest", Title: "剧"}, Index: 1}
	headers := map[string]string{"X-Subtitle-Token": "secret", "Referer": "https://ignored.example/"}
	media := ProviderMedia{
		URL:     upstream.URL + "/video.mp4",
		Referer: "https://site.example/watch",
		Subtitles: []MediaSubtitle{
			{URL: upstream.URL + "/subs/zh.vtt", Label: "简体中文", Language: "zh-Hans", MIMEType: "text/vtt", Default: true, Headers: headers},
			{URL: upstream.URL + "/subs/zh.m3u8?token=abc", Label: "繁體中文", Language: "zh-Hant", MIMEType: "text/vtt", Headers: headers},
			{URL: upstream.URL + "/subs/en.srt", Label: "English", Language: "en", MIMEType: "application/x-subrip", Headers: headers},
		},
		Credentials: &MediaCredentials{Cookie: "sid=abc", Origin: upstream.URL, Referer: "https://site.example/watch", UserAgent: "SiteUA/1.0"},
	}
	saved := manager.downloadSubtitles(context.Background(), job, media)
	if len(saved) != 3 {
		t.Fatalf("expected 3 subtitles, got %+v", saved)
	}
	if saved[0].File != "subtitle-0.vtt" || saved[0].MIMEType != "text/vtt" || saved[0].Language != "zh-Hans" || !saved[0].Default {
		t.Fatalf("unexpected first subtitle: %+v", saved[0])
	}
	if saved[1].File != "subtitle-1.vtt" || saved[1].Language != "zh-Hant" {
		t.Fatalf("unexpected playlist subtitle: %+v", saved[1])
	}
	if saved[2].File != "subtitle-2.srt" || saved[2].MIMEType != "application/x-subrip" {
		t.Fatalf("unexpected srt subtitle: %+v", saved[2])
	}
	dir := manager.jobDirectory(job)
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if !strings.Contains(read("subtitle-0.vtt"), "简体") {
		t.Fatalf("vtt content missing: %q", read("subtitle-0.vtt"))
	}
	merged := read("subtitle-1.vtt")
	if strings.Count(merged, "WEBVTT") != 1 || !strings.Contains(merged, "第一句") || !strings.Contains(merged, "第二句") {
		t.Fatalf("playlist not merged: %q", merged)
	}
	if !strings.Contains(read("subtitle-2.srt"), "English") {
		t.Fatalf("srt content missing: %q", read("subtitle-2.srt"))
	}
}

func TestConversionKeepsSubtitlesBesideVideo(t *testing.T) {
	source := "subtitleconvtest"
	descriptor := SourceDescriptor{ID: source, Name: "测试源"}
	provider := &registryTestProvider{descriptor: descriptor}
	Register(descriptor, func(Host) Provider { return provider })
	t.Cleanup(func() { Unregister(source) })

	root := t.TempDir()
	dramaID := source + ":100"
	jobID := nativeDownloadID(dramaID, 1)
	record := &nativeDownloadRecord{
		nativeDownloadJob: nativeDownloadJob{
			ID: jobID, Drama: LibraryDrama{ID: dramaID, Source: source, Title: "测试剧"},
			Chapter: Chapter{ID: "ep1", Source: source, Title: "第1集"}, Index: 1,
			State: "converting",
			Subtitles: []nativeDownloadSubtitle{
				{File: "subtitle-0.vtt", Label: "简体中文", Language: "zh-Hans", MIMEType: "text/vtt", Default: true},
				{File: "subtitle-1.srt", Label: "English", Language: "en", MIMEType: "application/x-subrip"},
			},
		},
		File: "media.mp4",
	}
	manager := &nativeDownloads{root: root, jobs: map[string]*nativeDownloadRecord{jobID: record}, converting: map[string]bool{jobID: true}}
	dir := manager.jobDirectory(record.nativeDownloadJob)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"media.mp4": "video", nativeConversionFile: "converted",
		"subtitle-0.vtt": "WEBVTT\n", "subtitle-1.srt": "1\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.finishConversion(jobID, "done", 0); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, "测试剧")
	for _, name := range []string{"第1集.mp4", "第1集.zh-Hans.vtt", "第1集.en.srt"} {
		if info, err := os.Stat(filepath.Join(folder, name)); err != nil || info.Size() == 0 {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("job dir should be removed: %v", err)
	}
	if len(record.Subtitles) != 2 || record.Subtitles[0].File != "第1集.zh-Hans.vtt" || record.Subtitles[1].File != "第1集.en.srt" {
		t.Fatalf("unexpected record subtitles: %+v", record.Subtitles)
	}

	engine := &nativeEngine{downloader: &Downloader{}}
	engine.downloads = manager
	manager.engine = engine
	plan, found, err := manager.localPlan(dramaID, 1)
	if err != nil || !found {
		t.Fatalf("localPlan found=%v err=%v", found, err)
	}
	if len(plan.Subtitles) != 2 {
		t.Fatalf("expected 2 local subtitles, got %+v", plan.Subtitles)
	}
	want := nativeLocalFileURL(filepath.Join(folder, "第1集.zh-Hans.vtt"))
	if plan.Subtitles[0].URL != want || !plan.Subtitles[0].Default || plan.Subtitles[0].Label != "简体中文" || plan.Subtitles[0].MIMEType != "text/vtt" {
		t.Fatalf("unexpected local subtitle: %+v want %s", plan.Subtitles[0], want)
	}
	if plan.Subtitles[1].URL != nativeLocalFileURL(filepath.Join(folder, "第1集.en.srt")) || plan.Subtitles[1].MIMEType != "application/x-subrip" {
		t.Fatalf("unexpected local subtitle: %+v", plan.Subtitles[1])
	}

	if err := manager.removeFiles(*record); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"第1集.mp4", "第1集.zh-Hans.vtt", "第1集.en.srt"} {
		if _, err := os.Stat(filepath.Join(folder, name)); !os.IsNotExist(err) {
			t.Fatalf("%s should be removed", name)
		}
	}
}
