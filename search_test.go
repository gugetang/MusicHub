package main

import "testing"

func TestInterleaveAndDedupe(t *testing.T) {
	lists := [][]SearchResult{
		{{Source: "netease", Title: "晴天", Artist: "周杰伦"}, {Source: "netease", Title: "晴天", Artist: "周杰伦"}, {Source: "netease", Title: "稻香", Artist: "周杰伦"}},
		{{Source: "qq", Title: "晴天", Artist: "周杰伦"}},
		{{Source: "kugou", Title: "晴天", Artist: "周杰伦"}, {Source: "kugou", Title: "夜曲", Artist: "周杰伦"}},
	}
	out := dedupeResults(interleaveResults(lists))
	// 交错顺序 netease/qq/kugou 轮流；同源重复去掉，跨源同名保留
	want := []string{"netease:晴天", "qq:晴天", "kugou:晴天", "kugou:夜曲", "netease:稻香"}
	if len(out) != len(want) {
		t.Fatalf("len=%d want %d: %+v", len(out), len(want), out)
	}
	for i, w := range want {
		if got := out[i].Source + ":" + out[i].Title; got != w {
			t.Fatalf("[%d]=%s want %s", i, got, w)
		}
	}
}

func TestParseQQSearch(t *testing.T) {
	data := []byte(`{"code":0,"req_1":{"code":0,"data":{"body":{"song":{"list":[
		{"mid":"003vFve31uYrGp","name":"摇滚圣徒","interval":228,
		 "singer":[{"name":"周杰伦"},{"name":"Hosea"}],
		 "album":{"mid":"004TbYbW1uyTmq","name":"摇滚圣徒"},
		 "mv":{"vid":""}}
	]}}}}}`)
	res, err := parseQQSearch(data)
	if err != nil || len(res) != 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	r := res[0]
	if r.ID != "003vFve31uYrGp" || r.Source != "qq" || r.Artist != "周杰伦、Hosea" || r.Duration != 228 || r.Cover == "" {
		t.Fatalf("bad parse: %+v", r)
	}
}
