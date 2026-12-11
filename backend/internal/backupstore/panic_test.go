package backupstore

import "testing"

func TestPanicMarksJobFailed(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	job, err := s.RecordJob(Job{Status: "running"})
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("panic was not propagated")
			}
		}()
		defer s.FailJobOnPanic(job.ID)
		panic("test")
	}()
	got, ok := s.GetJob(job.ID)
	if !ok || got.Status != "error" || got.Stage != "failed" {
		t.Fatalf("job = %+v, exists = %v", got, ok)
	}
}
