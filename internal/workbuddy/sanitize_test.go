package workbuddy

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitize(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"plain", "今天天气很好。", "今天天气很好。"},
		{"no punctuation", "今天天气很好", "今天天气很好。"},
		{"heading", "# 重要提示\n请先备份数据", "重要提示。请先备份数据。"},
		{"bold", "**重要提示**请先备份数据", "重要提示请先备份数据。"},
		{"inline code", "`npm install` 之后运行", "npm install 之后运行。"},
		{"link", "[重要提示](https://example.com)请先备份数据", "重要提示请先备份数据。"},
		{"bare url", "重要提示 https://example.com 请先备份数据", "重要提示 请先备份数据。"},
		{"image", "![示意图](https://example.com/a.png)说明", "说明。"},
		{"fence", "```\nconst a = 1;\n```\n结束", "结束。"},
		{"table", "| 姓名 | 年龄 |\n| --- | --- |\n| 张三 | 30 |", "姓名，年龄。张三，30。"},
		{"rule", "第一段\n---\n第二段", "第一段。第二段。"},
		{"html", "<div>hello</div>", "hello。"},
		{"ssml", "<speak>你好</speak>", "你好。"},
		{"blockquote", "> 重要提示", "重要提示。"},
		{"bullets", "- 第一点\n- 第二点", "第一点。第二点。"},
		{"numbered", "1. 第一点\n2. 第二点", "第一点。第二点。"},
		{"empty", "", ""},
		{"only markup", "```\ncode\n```", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Sanitize(c.in); got != c.want {
				t.Fatalf("Sanitize(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestSplit(t *testing.T) {
	text := strings.Repeat("这是第一句话。", 40)
	chunks := Split(text, 100)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	for _, chunk := range chunks {
		if n := utf8.RuneCountInString(chunk); n > 101 {
			t.Fatalf("chunk has %d runes: %q", n, chunk)
		}
		if !strings.HasSuffix(chunk, "。") {
			t.Fatalf("chunk does not end with a pause: %q", chunk)
		}
	}
}

func TestSplitHardCutsLongSentence(t *testing.T) {
	text := strings.Repeat("很长的一句话", 60) + "。"
	chunks := Split(text, 80)
	if len(chunks) < 2 {
		t.Fatalf("expected hard split, got %d chunks", len(chunks))
	}
	for _, chunk := range chunks {
		if n := utf8.RuneCountInString(chunk); n > 81 {
			t.Fatalf("chunk has %d runes", n)
		}
	}
}
