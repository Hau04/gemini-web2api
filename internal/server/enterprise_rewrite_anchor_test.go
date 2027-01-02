package server

import "testing"

func TestFindRewriteAnchor(t *testing.T) {
	tools := "tools:x"
	cases := []struct {
		name string
		prev []string
		cur  []string
		want int
		ok   bool
	}{
		{
			name: "earlier message rewritten, last held message still present",
			prev: []string{tools, "sys", "task", "a1", "t1", "a2", "t2"},
			cur:  []string{tools, "sys", "task-EDITED", "a1", "t1", "a2", "t2", "a3", "t3"},
			// t2 sits at cur index 6: the session holds req.Messages[:6], a3/t3 are new.
			want: 6, ok: true,
		},
		{
			name: "compaction: history replaced by summary, recent messages kept verbatim",
			prev: []string{tools, "sys", "task", "a1", "t1", "a2", "t2", "a3", "t3"},
			cur:  []string{tools, "sys", "summary", "a3", "t3", "a4", "t4"},
			want: 4, ok: true,
		},
		{
			name: "last held message itself rewritten, one before it survives",
			prev: []string{tools, "sys", "task", "a1", "t1", "a2", "t2"},
			cur:  []string{tools, "sys", "task", "a1", "t1", "a2", "t2-TRIMMED", "a3"},
			want: 5, ok: true,
		},
		{
			name: "completely new transcript",
			prev: []string{tools, "sys", "task", "a1", "t1"},
			cur:  []string{tools, "sys2", "other", "b1"},
			ok:   false,
		},
		{
			name: "nothing new after the anchor (client retry)",
			prev: []string{tools, "sys", "task-old", "a1", "t1"},
			cur:  []string{tools, "sys", "task-new", "a1", "t1"},
			ok:   false,
		},
		{
			name: "repeated short message without matching predecessor cannot anchor",
			prev: []string{tools, "sys", "task", "a1", "continue"},
			cur:  []string{tools, "sys", "other", "b1", "continue", "b2"},
			ok:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := findRewriteAnchor(tc.prev, tc.cur)
			if ok != tc.ok || (ok && got != tc.want) {
				t.Fatalf("findRewriteAnchor = (%d, %v), want (%d, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestAdditiveToolChange(t *testing.T) {
	prev := map[string]bool{"Read": true, "Edit": true}
	if added, ok := additiveToolChange([]string{"tools:a"}, []string{"tools:a"}, prev, prev); !ok || len(added) != 0 {
		t.Fatalf("unchanged tools: got %v %v", added, ok)
	}
	cur := map[string]bool{"Read": true, "Edit": true, "Bash": true}
	if added, ok := additiveToolChange([]string{"tools:a"}, []string{"tools:b"}, prev, cur); !ok || len(added) != 1 || added[0] != "Bash" {
		t.Fatalf("added tool: got %v %v", added, ok)
	}
	removed := map[string]bool{"Read": true}
	if _, ok := additiveToolChange([]string{"tools:a"}, []string{"tools:c"}, prev, removed); ok {
		t.Fatal("a removed tool must block session reuse")
	}
}
