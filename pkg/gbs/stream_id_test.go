package gbs

import "testing"

// 回归测试：流 ID 必须按类型隔离
//
// 背景：实时预览、回放、下载曾共用同一个 ZLM StreamID（通道 ID），
// 后发起者会收到 "This stream already exists"，表现为前端弹窗
// "RTP服务器开启失败: zlm(300): This stream already exists"。
func TestPlayStreamIDIsolation(t *testing.T) {
	const chID = "34010000001320000002"

	live := PlayStreamID(chID, 0)
	playback := PlayStreamID(chID, 1)
	download := PlayStreamID(chID, 2)

	// 实时预览必须保持原通道 ID（前端与 AI 分析依赖该约定，不能改）
	if live != chID {
		t.Fatalf("实时流 ID 应等于通道 ID，实际 %q", live)
	}

	// 三种类型必须互不相同，否则会抢占同一 RTP 服务器
	if playback == live || download == live || playback == download {
		t.Fatalf("流 ID 必须按类型隔离：live=%q playback=%q download=%q", live, playback, download)
	}

	// 后缀约定
	if playback != chID+"_playback" {
		t.Fatalf("回放流 ID 应为 %s_playback，实际 %s", chID, playback)
	}
	if download != chID+"_download" {
		t.Fatalf("下载流 ID 应为 %s_download，实际 %s", chID, download)
	}

	// 非 0/1/2 的 T 值退化为实时流，保证向后兼容
	if PlayStreamID(chID, 99) != chID {
		t.Fatal("未知 T 值应退化为实时流 ID")
	}
}

// 回归测试：BYE 处理能从带后缀的 streamID 还原真实通道 ID
func TestStreamIDSuffixRoundTrip(t *testing.T) {
	const chID = "34010000001320000002"
	cases := []struct {
		name    string
		stream  string
		channel string
	}{
		{"实时", PlayStreamID(chID, 0), chID},
		{"回放", PlayStreamID(chID, 1), chID},
		{"下载", PlayStreamID(chID, 2), chID},
	}
	for _, c := range cases {
		got := trimStreamIDSuffix(c.stream)
		if got != c.channel {
			t.Errorf("%s: streamID %q 应还原为通道 %q，实际 %q", c.name, c.stream, c.channel, got)
		}
	}

	// 通道 ID 自身含保留后缀时，只剥离一层（回放流会得到 xxx_playback_playback）
	if got := trimStreamIDSuffix("ch_playback" + playbackStreamSuffix); got != "ch_playback" {
		t.Errorf("应只剥离一层后缀，实际 %q", got)
	}
}
