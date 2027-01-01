package searchindex

// 缺集判定（P1-1）单测：纯函数，直接喂切片，不碰库、不碰网络。
//
// 四条要守住的事实：
//  1. 少 2 个真实集号时**不判断**（否则「只有第 8 集」会被报成「缺 1-7」）；
//  2. 缺口只在 [min,max] 内算，最大集号之后不猜「还缺」；
//  3. 真实集号重复 / 乱序 / 混 0 都不影响结论；
//  4. 文案压缩规则：连续 ≥3 才成区间，2 个连号仍逐条列（免得「5-6」被当成 6 集）。

import (
	"reflect"
	"testing"
)

func TestDistinctEpisodes(t *testing.T) {
	cases := []struct {
		name string
		in   []int
		want []int
	}{
		{"空", nil, []int{}},
		{"乱序去重并丢 0", []int{9, 3, 0, 3, 7, -2}, []int{3, 7, 9}},
		{"全是 0", []int{0, 0}, []int{}},
	}
	for _, c := range cases {
		if got := DistinctEpisodes(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: DistinctEpisodes(%v) = %v, want %v", c.name, c.in, got, c.want)
		}
	}
	// 输入不许被改（调用方传的是库读出来的切片）。
	in := []int{5, 1, 3}
	_ = DistinctEpisodes(in)
	if !reflect.DeepEqual(in, []int{5, 1, 3}) {
		t.Errorf("DistinctEpisodes 改写了入参：%v", in)
	}
}

func TestMissingEpisodes(t *testing.T) {
	cases := []struct {
		name string
		in   []int
		want []int
	}{
		{"空不判断", nil, []int{}},
		{"单个集号不判断", []int{8}, []int{}},
		{"连号不缺", []int{1, 2, 3, 4, 5}, []int{}},
		{"中间缺一节", []int{1, 2, 4, 5}, []int{3}},
		{"两段缺口", []int{1, 3, 7, 9}, []int{2, 4, 5, 6, 8}},
		{"乱序重复混 0", []int{9, 0, 1, 3, 3}, []int{2, 4, 5, 6, 7, 8}},
		{"最大集号之后不猜", []int{1, 2, 3}, []int{}},
		{"从第 5 集开始只算 5 到 max", []int{5, 7}, []int{6}},
	}
	for _, c := range cases {
		if got := MissingEpisodes(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: MissingEpisodes(%v) = %v, want %v", c.name, c.in, got, c.want)
		}
	}
}

func TestEpisodeRangeText(t *testing.T) {
	cases := []struct {
		in   []int
		want string
	}{
		{nil, ""},
		{[]int{5}, "5"},
		{[]int{3, 7}, "3、7"},
		{[]int{5, 6}, "5、6"},
		{[]int{5, 6, 7}, "5-7"},
		{[]int{3, 7, 8, 9, 11}, "3、7-9、11"},
		{[]int{1, 2, 3, 10, 12, 13}, "1-3、10、12、13"},
	}
	for _, c := range cases {
		if got := EpisodeRangeText(c.in); got != c.want {
			t.Errorf("EpisodeRangeText(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestEpisodeGapSummary(t *testing.T) {
	cases := []struct {
		name string
		in   []int
		want string
	}{
		{"不足 2 个不判断", []int{8}, ""},
		{"空", nil, ""},
		{"连号", []int{1, 2, 3}, "集号连号，不缺集"},
		{"有缺口", []int{1, 3, 7, 8, 9}, "缺 4 集：2、4-6"},
		{"重复不影响", []int{1, 1, 3}, "缺 1 集：2"},
	}
	for _, c := range cases {
		if got := EpisodeGapSummary(c.in); got != c.want {
			t.Errorf("%s: EpisodeGapSummary(%v) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// 真实库里最常见的一类：同一部剧跨批采集，集号分布稀疏。缺口必须能一次说清。
func TestEpisodeGapSummaryRealisticSparse(t *testing.T) {
	got := EpisodeGapSummary([]int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 15, 16, 20})
	if want := "缺 5 集：13、14、17-19"; got != want {
		t.Errorf("EpisodeGapSummary = %q, want %q", got, want)
	}
}
