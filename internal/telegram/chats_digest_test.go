package telegram

import "testing"

// 集合摘要必须只跟「哪些会话」有关，跟顺序、跟实时未读数都无关。
//
// 数据兼容是拿它当锚的：未读总数会随服务端实时变，几秒就能差几条；
// 如果有人把它写成「按顺序拼」，同一批会话换个排序就得出不同摘要，
// 那条锚就废了，而且废得很安静。
func TestChatIDsDigest(t *testing.T) {
	a := []Chat{{ID: 1, UnreadCount: 5}, {ID: 2, UnreadCount: 0}, {ID: 3}}
	b := []Chat{{ID: 3}, {ID: 1, UnreadCount: 999}, {ID: 2}}
	if got, want := ChatIDsDigest(a), ChatIDsDigest(b); got != want {
		t.Fatalf("同批会话换了顺序/未读，摘要应相同：%s != %s", got, want)
	}
	c := []Chat{{ID: 1}, {ID: 2}, {ID: 4}}
	if ChatIDsDigest(a) == ChatIDsDigest(c) {
		t.Fatal("会话集合变了，摘要不该相同")
	}
	if got := ChatIDsDigest(nil); len(got) != 16 {
		t.Fatalf("空集合也要给稳定的 16 位摘要，得到 %q", got)
	}
	if got, want := len(ChatIDsDigest(a)), 16; got != want {
		t.Fatalf("摘要长度应为 %d，得到 %d", want, got)
	}
}
