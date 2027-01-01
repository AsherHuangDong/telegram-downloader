package searchindex

// 本文件是「缺集判定」的**唯一实现**（P1-1，2027-01-01）。
//
// 三条硬约束（改之前先读）：
//  1. 只吃**真实集号**（guessed=0）：调用方必须先把 EstablishedEpisodes 的结果喂进来。
//     推测号（guessed=1）是同段连续编号出来的展示排序号，混进来会把「缺集」算成假缺口。
//  2. 纯函数、无 IO、不写库：缺集是**只读展示**，不参与采集、不改索引写入、不触发下载。
//  3. 口径写死一处：区间取 [最小集号, 最大集号]，中间没有的即缺口。
//     「最大集号之后还有没有」不可知（服务端没告诉我们总集数），所以不猜「后面还缺」。
//
// 为什么不放 service：缺集是业务口径，和 EstablishedEpisodes 必须住在一起；
// internal/service 只做只读查询，把口径搬过去就等于有了两份。

import (
	"sort"
	"strconv"
	"strings"
)

// missingJudgeMinEpisodes 是「够不够判断缺集」的门槛：至少 2 个不同的真实集号。
//
// 只有 1 个真实集号（比如「第 8 集」）时，1~7 是不是缺，服务端没给总集数，无从判断；
// 报「缺 7 集」等于撒谎。0 个同理。
const missingJudgeMinEpisodes = 2

// DistinctEpisodes 去重 + 丢掉 <=0 的集号 + 升序。输入不被修改。
func DistinctEpisodes(episodes []int) []int {
	out := make([]int, 0, len(episodes))
	seen := make(map[int]struct{}, len(episodes))
	for _, n := range episodes {
		if n <= 0 {
			continue
		}
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// MissingEpisodes 返回 [最小集号, 最大集号] 之间缺的集号（升序）。
//
// 少 2 个集号以上不做判断，返回空切片：见 missingJudgeMinEpisodes 的理由。
// 输入里重复/乱序/0 都无害（内部先 DistinctEpisodes）。
func MissingEpisodes(established []int) []int {
	eps := DistinctEpisodes(established)
	if len(eps) < missingJudgeMinEpisodes {
		return []int{}
	}
	have := make(map[int]struct{}, len(eps))
	for _, n := range eps {
		have[n] = struct{}{}
	}
	out := make([]int, 0, 8)
	for n := eps[0]; n <= eps[len(eps)-1]; n++ {
		if _, ok := have[n]; !ok {
			out = append(out, n)
		}
	}
	return out
}

// EpisodeRangeText 把升序集号压成「3、7-9」这种紧凑写法；空切片返回空串。
//
// 连续 3 个以上才合并成区间（2 个连号写成「5、6」比「5-6」更好读，也避免和区间混淆）。
func EpisodeRangeText(eps []int) string {
	if len(eps) == 0 {
		return ""
	}
	var parts []string
	for i := 0; i < len(eps); {
		j := i
		for j+1 < len(eps) && eps[j+1] == eps[j]+1 {
			j++
		}
		switch {
		case j-i >= 2:
			parts = append(parts, strconv.Itoa(eps[i])+"-"+strconv.Itoa(eps[j]))
		default:
			for k := i; k <= j; k++ {
				parts = append(parts, strconv.Itoa(eps[k]))
			}
		}
		i = j + 1
	}
	return strings.Join(parts, "、")
}

// EpisodeGapSummary 生成缺集的一句话口径（给列表行与详情头用同一句）。
//
//	""                 → 不足 2 个真实集号，不做判断（前端此时不显示缺口）
//	"集号连号，不缺集"   → 有缺口判断资格但没缺
//	"缺 3 集：3、7-9"   → 有缺口
func EpisodeGapSummary(established []int) string {
	_, summary := EpisodeGap(established)
	return summary
}

// EpisodeGap 一次算出「缺哪些集」+「那句话」，避免两处各算一遍导致数字与文案打架。
//
// 列表行要数字（MissingCount），详情要明细（Missing 集号列表），两者必须同源。
func EpisodeGap(established []int) (missing []int, summary string) {
	eps := DistinctEpisodes(established)
	if len(eps) < missingJudgeMinEpisodes {
		return []int{}, ""
	}
	missing = MissingEpisodes(eps)
	if len(missing) == 0 {
		return []int{}, "集号连号，不缺集"
	}
	return missing, "缺 " + strconv.Itoa(len(missing)) + " 集：" + EpisodeRangeText(missing)
}
