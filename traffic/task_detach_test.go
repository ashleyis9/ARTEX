package traffic

import (
	"fmt"
	"testing"
)

// seedTaskExchanges inserts exchanges directly, tagged with a task id.
func seedTaskExchanges(t *testing.T, tr *Traffic, taskID, host, idPrefix string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%s-%04d", idPrefix, i)
		if _, err := tr.DB().Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path,task_id)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, id, i+1, host, "GET", "/", "http://"+host+"/"+id, 200, "text/plain", 0, 0, "", taskID); err != nil {
			t.Fatalf("seed exchange: %v", err)
		}
		if _, err := tr.DB().Exec(`INSERT INTO exchange_bodies(id,req_head,req_body,resp_head,resp_body) VALUES(?,'','','','')`, id); err != nil {
			t.Fatalf("seed body: %v", err)
		}
	}
}

// TestDetachTaskTrafficRemovesOnlyThatTask: rows tagged with the deleted task
// id go away; another task's rows on the same host and untagged (task_id='')
// rows stay unless their host was exclusively the deleted task's.
func TestDetachTaskTrafficRemovesOnlyThatTask(t *testing.T) {
	tr, _ := openTraffic(t)
	const shared = "shared.example.com"
	seedTaskExchanges(t, tr, "7", shared, "t7", 12)
	seedTaskExchanges(t, tr, "8", shared, "t8", 5)
	seedTaskExchanges(t, tr, "", shared, "panel", 3)

	got, err := tr.CountTaskTraffic("7")
	if err != nil || got != 12 {
		t.Fatalf("CountTaskTraffic=%d,%v want 12,nil", got, err)
	}
	n, err := tr.DetachTaskTraffic("7", nil)
	if err != nil || n != 12 {
		t.Fatalf("DetachTaskTraffic=%d,%v want 12,nil", n, err)
	}
	var left int
	if err := tr.DB().QueryRow(`SELECT COUNT(*) FROM exchanges`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 8 {
		t.Fatalf("remaining exchanges=%d, want 8 (other task + untagged)", left)
	}
	var bodies int
	if err := tr.DB().QueryRow(`SELECT COUNT(*) FROM exchange_bodies`).Scan(&bodies); err != nil {
		t.Fatal(err)
	}
	if bodies != 8 {
		t.Fatalf("remaining bodies=%d, want 8", bodies)
	}
	// second call is idempotent
	if n, err := tr.DetachTaskTraffic("7", nil); err != nil || n != 0 {
		t.Fatalf("second DetachTaskTraffic=%d,%v want 0,nil", n, err)
	}
}

// TestDetachTaskTrafficSweepsExclusiveHostUntagged: on a host that belonged
// only to the deleted task, untagged (legacy/panel) rows are removed as well.
func TestDetachTaskTrafficSweepsExclusiveHostUntagged(t *testing.T) {
	tr, _ := openTraffic(t)
	const exclusive = "only.example.com"
	const shared = "shared2.example.com"
	seedTaskExchanges(t, tr, "9", exclusive, "t9", 4)
	seedTaskExchanges(t, tr, "", exclusive, "panel1", 2)
	seedTaskExchanges(t, tr, "9", shared, "t9s", 2)
	seedTaskExchanges(t, tr, "", shared, "panel2", 3)

	n, err := tr.DetachTaskTraffic("9", []string{exclusive})
	if err != nil {
		t.Fatal(err)
	}
	if n != 8 { // 4 task rows + 2 untagged on exclusive + 2 task rows on shared
		t.Fatalf("DetachTaskTraffic=%d, want 8", n)
	}
	var left int
	if err := tr.DB().QueryRow(`SELECT COUNT(*) FROM exchanges WHERE host=?`, shared).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 3 {
		t.Fatalf("shared host untagged rows=%d, want 3", left)
	}
}
