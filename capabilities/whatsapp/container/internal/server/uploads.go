package server

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"sync"
	"time"

	"selu-agent-whatsapp/internal/contract"
	"selu-agent-whatsapp/internal/pb"
)

const (
	// A file waits for its call only for a moment: the server sends the
	// call right after the file.
	uploadKept = 10 * time.Minute
	// How many files wait at once.  A call takes one.
	uploadsKept = 2
)

// upload is a file the server handed over for the next call of a file
// tool.
type upload struct {
	filename, mimeType string
	data               []byte
	// size is how large the file is; over is set for one larger than the
	// skill takes, whose bytes are not kept.
	size int
	over bool
	at   time.Time
}

// uploads is the shelf of files that wait for their call.  They are kept
// in memory only, never in the store.
type uploads struct {
	max int // the largest file taken, in bytes
	now func() time.Time

	mu    sync.Mutex
	files map[string]*upload
	order []string
}

func (u *uploads) put(f *upload) string {
	raw := make([]byte, 12)
	_, _ = rand.Read(raw)
	id := "in-" + hex.EncodeToString(raw)
	f.at = u.now()
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.files == nil {
		u.files = map[string]*upload{}
	}
	u.expire()
	for len(u.order) >= uploadsKept {
		delete(u.files, u.order[0])
		u.order = u.order[1:]
	}
	u.files[id] = f
	u.order = append(u.order, id)
	return id
}

// expire drops what waited too long.  The caller holds the lock.
func (u *uploads) expire() {
	kept := u.order[:0]
	for _, id := range u.order {
		if f := u.files[id]; f != nil && u.now().Sub(f.at) < uploadKept {
			kept = append(kept, id)
		} else {
			delete(u.files, id)
		}
	}
	u.order = kept
}

// take reads the file argument of a call and takes its file off the
// shelf.  Every entry of the argument is taken off, so nothing stays
// behind from a call that is refused.
func (u *uploads) take(arg any) (*upload, *contract.Failure) {
	list, _ := arg.([]any)
	var ids []string
	old := false
	for _, raw := range list {
		entry, _ := raw.(map[string]any)
		if id, _ := entry["capability_artifact_id"].(string); id != "" {
			ids = append(ids, id)
		} else if id, _ := entry["artifact_id"].(string); id != "" {
			old = true
		}
	}
	u.mu.Lock()
	u.expire()
	var found []*upload
	for _, id := range ids {
		if f := u.files[id]; f != nil {
			found = append(found, f)
			delete(u.files, id)
		}
	}
	kept := u.order[:0]
	for _, id := range u.order {
		if u.files[id] != nil {
			kept = append(kept, id)
		}
	}
	u.order = kept
	u.mu.Unlock()

	switch {
	case len(list) == 0:
		return nil, contract.Fail("file_required", "There is no file to send: pass the picture or file as %s, a list with one entry {\"artifact_id\": …} holding the artifact_id of a file in this conversation. Nothing was sent.", contract.FileArgument)
	case len(list) > 1:
		return nil, contract.Fail("one_file_per_message", "One picture or file is sent per call, and each is asked about on its own. Call once for each. Nothing was sent.")
	case old && len(ids) == 0:
		// The server passed the id on without handing the file over.
		return nil, contract.Fail("selu_too_old", "This Selu is too old to hand a file to WhatsApp: it has to be updated before pictures and files can be sent. Nothing was sent.")
	case len(ids) == 0:
		return nil, contract.Fail("file_required", "The entry in %s names no file: it needs the artifact_id of a file in this conversation. Nothing was sent.", contract.FileArgument)
	case len(found) == 0:
		return nil, contract.Fail("file_gone", "The file did not arrive with this call. Nothing was sent. Try again; if the picture is from a while ago, it may have to be made or sent again first.")
	case found[0].over:
		return nil, contract.Fail("file_too_large", "The file is %.1f MB; this skill sends at most %d MB on WhatsApp. Nothing was sent.", float64(found[0].size)/(1<<20), u.max>>20)
	}
	return found[0], nil
}

// UploadInputArtifact takes a file of the conversation that the next call
// of a file tool sends.  The server calls it after the person's yes.
func (s *Server) UploadInputArtifact(stream pb.Capability_UploadInputArtifactServer) error {
	f := &upload{}
	for {
		chunk, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if f.filename == "" {
			f.filename = chunk.GetFilename()
		}
		if f.mimeType == "" {
			f.mimeType = chunk.GetMimeType()
		}
		f.size += len(chunk.GetData())
		if f.size > s.uploads.max {
			// Too large: the rest is read and dropped, and the call that
			// follows says so in its own words, which reach the person.
			f.over, f.data = true, nil
			continue
		}
		f.data = append(f.data, chunk.GetData()...)
	}
	id := s.uploads.put(f)
	return stream.SendAndClose(&pb.UploadInputArtifactResponse{CapabilityArtifactId: id, SizeBytes: uint64(f.size)})
}
