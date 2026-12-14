package core

import (
	"reflect"
	"testing"
)

func TestNormalizeQualities(t *testing.T) {
	got := normalizeQualities([]int{0, -1, 240, 1080, 720, 1080, 9999})
	want := []int{1080, 720, 240}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalizeQualities = %v, want %v", got, want)
	}
}

func TestDeclaredQualitiesDoNotBecomePlaybackRoutes(t *testing.T) {
	media := ProviderMedia{
		URL:       "https://cdn.example/video.mpd?token=1",
		Qualities: []int{1080, 720, 480},
	}
	choice := nativePlaybackChoices(media, 720)
	if len(choice.media) != 1 {
		t.Fatalf("声明式档位不应生成额外线路，得到 %d 条", len(choice.media))
	}
	if choice.media[0].URL != media.URL {
		t.Fatalf("播放地址被意外替换为 %s", choice.media[0].URL)
	}
	want := []int{1080, 720, 480}
	if !reflect.DeepEqual(choice.qualities, want) {
		t.Fatalf("qualities = %v, want %v", choice.qualities, want)
	}
}

func TestVariantQualitiesFilterPlaybackRoutes(t *testing.T) {
	root := "https://cdn.example/master.m3u8?token=1"
	media := ProviderMedia{
		URL:       root,
		Qualities: []int{1080, 720},
		Variants: []ProviderMedia{
			{URL: "https://cdn.example/1080.m3u8?token=1", Quality: 1080},
			{URL: "https://cdn.example/720.m3u8?token=1", Quality: 720},
		},
	}
	choice := nativePlaybackChoices(media, 720)
	if len(choice.media) != 1 || choice.media[0].URL != "https://cdn.example/720.m3u8?token=1" {
		t.Fatalf("按 quality 过滤线路失败：%+v", choice.media)
	}
	if !reflect.DeepEqual(choice.qualities, []int{1080, 720}) {
		t.Fatalf("qualities = %v", choice.qualities)
	}
}
