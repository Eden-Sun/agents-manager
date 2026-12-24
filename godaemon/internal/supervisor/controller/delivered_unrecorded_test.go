package controller

import "testing"

func TestADeliveryThatCouldNotBeRecordedIsNotAnnounced(t *testing.T) {
	e := newEnv(t, "CREATE TABLE lost_delivery (id INTEGER PRIMARY KEY); CREATE TRIGGER lose_delivery BEFORE UPDATE OF status ON supervisor_assignments WHEN NEW.status = 'delivered' AND EXISTS (SELECT 1 FROM lost_delivery) BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END;")
	a := e.assign("unrecorded-1", "w1", "做 X")
	e.exec("INSERT INTO lost_delivery (id) VALUES (1)")
	e.c.Dispatch(e.ctx, a.ID)
	if e.get(a.ID).Status == "delivered" {
		t.Fatal("the fixture did not block the write")
	}
	for _, ev := range e.ev.list {
		if ev["status"] == "delivered" {
			t.Fatalf("announced a delivery that is not on record: %v", ev)
		}
	}
	e.exec("DELETE FROM lost_delivery")
	e.c.Dispatch(e.ctx, a.ID)
	if e.get(a.ID).Status != "delivered" || len(e.ev.list) == 0 || e.ev.list[len(e.ev.list)-1]["status"] != "delivered" {
		t.Fatalf("the re-dispatch records and announces it: %+v %v", e.get(a.ID), e.ev.list)
	}
}
