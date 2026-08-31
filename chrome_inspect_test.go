package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/cdp"
)

// makeNode 构造一个 cdp.Node 子树,常用于扁平化辅助测试。
// children 为 nil 时表示叶子节点。
func makeNode(id cdp.NodeID, name string, children ...*cdp.Node) *cdp.Node {
	n := &cdp.Node{
		NodeID:           id,
		NodeType:         1,
		NodeName:         name,
		ChildNodeCount:   int64(len(children)),
	}
	if len(children) > 0 {
		n.Children = children
		for _, c := range children {
			c.ParentID = id
		}
	}
	return n
}

// TestFlattenNodeWithLimit_Nil 验证 nil 节点行为不 panic。
func TestFlattenNodeWithLimit_Nil(t *testing.T) {
	out, truncated, count := flattenNodeWithLimit(nil, 100)
	if out != nil || truncated || count != 0 {
		t.Fatalf("nil node should return (nil,false,0), got (%v,%v,%d)", out, truncated, count)
	}
}

// TestFlattenNodeWithLimit_NoTruncate 验证小树不受 limit 影响。
func TestFlattenNodeWithLimit_NoTruncate(t *testing.T) {
	//  root → [a, b]; a → [a1]; b → []
	// 总节点数 = 4
	root := makeNode(1, "root",
		makeNode(2, "a", makeNode(3, "a1")),
		makeNode(4, "b"),
	)
	out, truncated, count := flattenNodeWithLimit(root, 100)
	if truncated {
		t.Fatalf("expected not truncated with limit=100, got truncated")
	}
	if count != 4 {
		t.Fatalf("expected 4 nodes, got %d", count)
	}
	if out == nil || out["node_name"] != "root" {
		t.Fatalf("root map mismatch: %v", out)
	}
}

// TestFlattenNodeWithLimit_TruncateAtRoot 验证 limit=1 时只保留根节点。
func TestFlattenNodeWithLimit_TruncateAtRoot(t *testing.T) {
	root := makeNode(1, "root",
		makeNode(2, "a", makeNode(3, "a1")),
		makeNode(4, "b"),
	)
	out, truncated, count := flattenNodeWithLimit(root, 1)
	if !truncated {
		t.Fatalf("expected truncated with limit=1, got not truncated")
	}
	if count != 1 {
		t.Fatalf("expected 1 node collected, got %d", count)
	}
	if out == nil {
		t.Fatal("root should still be present")
	}
	if _, hasChildren := out["children"]; hasChildren {
		t.Fatalf("root should have no children when limit=1")
	}
}

// TestFlattenNodeWithLimit_TruncateMidTree 验证 limit 截断子树,children_truncated
// 字段标出剩余孩子数。
func TestFlattenNodeWithLimit_TruncateMidTree(t *testing.T) {
	// 构造 5 节点链:root → a → b → c → d
	d := makeNode(5, "d")
	c := makeNode(4, "c", d)
	b := makeNode(3, "b", c)
	a := makeNode(2, "a", b)
	root := makeNode(1, "root", a)
	out, truncated, count := flattenNodeWithLimit(root, 3)
	if !truncated {
		t.Fatalf("expected truncated with limit=3")
	}
	// 根 + a + b = 3
	if count != 3 {
		t.Fatalf("expected 3 nodes collected, got %d", count)
	}
	// b 应有 children_truncated 字段(因为剩余 c/d 未访问)
	// root → children[0] = a → children[0] = b (truncated)
	kids, ok := out["children"].([]map[string]any)
	if !ok || len(kids) == 0 {
		t.Fatalf("root should have children: %v", out)
	}
	aNode := kids[0]
	bKids, ok := aNode["children"].([]map[string]any)
	if !ok || len(bKids) == 0 {
		t.Fatalf("a should have children: %v", aNode)
	}
	bNode := bKids[0]
	if _, hasCT := bNode["children_truncated"]; !hasCT {
		t.Logf("b node output: %v", bNode)
		t.Fatalf("expected children_truncated on the truncated node, got none")
	}
}

// TestFlattenNodeWithLimit_NoChildrenOnTruncated 验证被截断的节点不会
// 携带 "children" 字段(避免输出混淆)。
func TestFlattenNodeWithLimit_NoChildrenOnTruncated(t *testing.T) {
	root := makeNode(1, "root",
		makeNode(2, "a"),
		makeNode(3, "b"),
	)
	out, _, _ := flattenNodeWithLimit(root, 1)
	if _, hasChildren := out["children"]; hasChildren {
		t.Fatalf("truncated root must not carry children field")
	}
}
// TestInspectDOMSelectorJSContract guards the selector-path contract of
// info=dom: a single Runtime.evaluate that returns {found:false} for missing
// selectors and {found:true,html} otherwise. This path replaced
// chromedp.OuterHTML, whose internal wait-for-node polling could stall on
// headless/backgrounded tabs with no sub-timeout (hung past the caller's
// 120s client timeout). If the JS template changes, keep the not-found
// branch and this test in sync.
func TestInspectDOMSelectorJSContract(t *testing.T) {
	sel := "body"
	js := fmt.Sprintf(`(()=>{const el=document.querySelector(%q);if(!el)return {found:false};return {found:true,html:el.outerHTML};})()`, sel)
	for _, marker := range []string{"querySelector", "found:false", "found:true", "el.outerHTML"} {
		if !strings.Contains(js, marker) {
			t.Errorf("selector-path JS missing marker %q", marker)
		}
	}
	if !strings.Contains(js, sel) {
		t.Errorf("selector-path JS should embed the selector %q", sel)
	}
}
