package backup

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// archiveWriter emits the framed stream. It holds at most one chunk payload in
// memory, which is what makes a repository of any size streamable: the bound is
// the chunk budget, never the corpus.
type archiveWriter struct {
	out         io.Writer
	chain       string
	chunkBytes  int
	chunkEvents int

	section Section
	payload bytes.Buffer
	records int

	chunkCount       int
	authorityRecords int
	eventRecords     int
	observations     int
	seedBasisRecords int
}

func newArchiveWriter(out io.Writer, header Header, chunkBytes, chunkEvents int) (*archiveWriter, error) {
	digest, err := headerDigest(header)
	if err != nil {
		return nil, err
	}
	header.HeaderDigest = digest
	line, err := json.Marshal(header)
	if err != nil {
		return nil, fmt.Errorf("encode backup archive header: %w", err)
	}
	if err := writeLine(out, line); err != nil {
		return nil, err
	}
	return &archiveWriter{out: out, chain: seedLink(line), chunkBytes: chunkBytes, chunkEvents: chunkEvents}, nil
}

// addAuthority appends one policy revision. Authority records are small and few,
// so they are not counted against the event budget.
func (w *archiveWriter) addAuthority(record AuthorityRecord) error {
	if err := w.begin(SectionAuthority); err != nil {
		return err
	}
	if err := w.append(record); err != nil {
		return err
	}
	w.authorityRecords++
	return w.maybeFlush()
}

// addEvent appends one retained signed event with its relay provenance.
func (w *archiveWriter) addEvent(record EventRecord) error {
	if err := w.begin(SectionHistory); err != nil {
		return err
	}
	if err := w.append(record); err != nil {
		return err
	}
	w.eventRecords++
	w.observations += len(record.Observations)
	return w.maybeFlush()
}

// addSeedBasis appends one checkpoint's exact replay basis. Seed-basis records
// are emitted after history because each of them is about a checkpoint event the
// history section carried, and a restore cannot resolve one until it holds that
// checkpoint.
func (w *archiveWriter) addSeedBasis(record SeedBasisRecord) error {
	if err := w.begin(SectionSeedBasis); err != nil {
		return err
	}
	if err := w.append(record); err != nil {
		return err
	}
	w.seedBasisRecords++
	return w.maybeFlush()
}

// begin closes the open chunk when the section changes, so one chunk is never a
// mix of authority and history and a reader can act on a whole chunk's kind.
func (w *archiveWriter) begin(section Section) error {
	if w.records != 0 && w.section != section {
		if err := w.flush(); err != nil {
			return err
		}
	}
	w.section = section
	return nil
}

func (w *archiveWriter) append(record any) error {
	line, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode backup archive %s record: %w", w.section, err)
	}
	w.payload.Write(line)
	w.payload.WriteByte('\n')
	w.records++
	return nil
}

func (w *archiveWriter) maybeFlush() error {
	if w.records >= w.chunkEvents || w.payload.Len() >= w.chunkBytes {
		return w.flush()
	}
	return nil
}

func (w *archiveWriter) flush() error {
	if w.records == 0 {
		return nil
	}
	payload := w.payload.Bytes()
	w.chunkCount++
	w.chain = chainLink(w.chain, payload)
	frame := ChunkFrame{
		Frame: frameChunk, Index: w.chunkCount, Section: w.section,
		RecordCount: w.records, PayloadBytes: len(payload),
		PayloadDigest: payloadDigest(payload), Chain: w.chain, Payload: payload,
	}
	line, err := json.Marshal(frame)
	if err != nil {
		return fmt.Errorf("encode backup archive chunk: %w", err)
	}
	if err := writeLine(w.out, line); err != nil {
		return err
	}
	w.payload.Reset()
	w.records = 0
	return nil
}

func (w *archiveWriter) close() (Trailer, error) {
	if err := w.flush(); err != nil {
		return Trailer{}, err
	}
	trailer := Trailer{
		Frame: frameTrailer, ChunkCount: w.chunkCount, AuthorityRecordCount: w.authorityRecords,
		EventCount: w.eventRecords, ObservationCount: w.observations,
		SeedBasisCount: w.seedBasisRecords, Chain: w.chain,
	}
	digest, err := trailerDigest(trailer)
	if err != nil {
		return Trailer{}, err
	}
	trailer.TrailerDigest = digest
	line, err := json.Marshal(trailer)
	if err != nil {
		return Trailer{}, fmt.Errorf("encode backup archive trailer: %w", err)
	}
	if err := writeLine(w.out, line); err != nil {
		return Trailer{}, err
	}
	return trailer, nil
}

func writeLine(out io.Writer, line []byte) error {
	if _, err := out.Write(line); err != nil {
		return err
	}
	_, err := out.Write([]byte("\n"))
	return err
}

// Chunk is one verified chunk handed to a consumer. Records are the payload's
// undecoded JSON lines: the chain has already proven the bytes, and only the
// consumer knows which record type this section holds.
type Chunk struct {
	Frame   ChunkFrame
	Records [][]byte
}

// Reader verifies an archive while streaming it. Verification is not a separate
// pass a caller could skip: a chunk is handed over only after its recomputed
// chain link matches, and the trailer is only reachable after every chunk has.
type Reader struct {
	source     *bufio.Reader
	header     Header
	chain      string
	chunkIndex int
	trailer    Trailer
	terminated bool

	authorityRecords int
	eventRecords     int
	seedBasisRecords int
	bytesRead        int64
}

// NewReader reads and verifies the header frame.
func NewReader(in io.Reader) (*Reader, error) {
	if in == nil {
		return nil, fmt.Errorf("archive reader requires an input stream")
	}
	reader := &Reader{source: bufio.NewReaderSize(in, 1<<16)}
	line, err := reader.line()
	if err != nil {
		return nil, err
	}
	var probe struct {
		Frame  string `json:"frame"`
		Schema string `json:"schema"`
	}
	if err := json.Unmarshal(line, &probe); err != nil {
		return nil, fmt.Errorf("%w: first frame is not a backup archive header: %v", ErrArchiveSchema, err)
	}
	if probe.Frame != frameHeader {
		return nil, fmt.Errorf("%w: first frame is %q, want %q", ErrArchiveSchema, probe.Frame, frameHeader)
	}
	if probe.Schema != ArchiveSchema {
		return nil, fmt.Errorf("%w: archive states schema %q, this binary reads %q", ErrArchiveSchema, probe.Schema, ArchiveSchema)
	}
	if err := json.Unmarshal(line, &reader.header); err != nil {
		return nil, fmt.Errorf("%w: decode header: %v", ErrArchiveSchema, err)
	}
	stated := reader.header.HeaderDigest
	recomputed, err := headerDigest(reader.header)
	if err != nil {
		return nil, err
	}
	if stated != recomputed {
		return nil, &ChainBreak{Frame: frameHeader, Index: 0, Expected: stated, Actual: recomputed}
	}
	if reader.header.ChunkBytes > maxFrameBytes {
		return nil, fmt.Errorf("%w: archive declares %d-byte chunks above the %d-byte frame bound",
			ErrArchiveSchema, reader.header.ChunkBytes, maxFrameBytes)
	}
	reader.chain = seedLink(line)
	return reader, nil
}

// Header is the verified header frame.
func (r *Reader) Header() Header { return r.header }

// BytesRead is how much of the stream has been consumed so far.
func (r *Reader) BytesRead() int64 { return r.bytesRead }

// Next returns the next verified chunk, or nil once the trailer has been read
// and verified.
func (r *Reader) Next() (*Chunk, error) {
	if r.terminated {
		return nil, nil
	}
	line, err := r.line()
	if err != nil {
		return nil, err
	}
	var probe struct {
		Frame string `json:"frame"`
	}
	if err := json.Unmarshal(line, &probe); err != nil {
		return nil, fmt.Errorf("%w: undecodable frame after chunk %d: %v", ErrArchiveIntegrity, r.chunkIndex, err)
	}
	switch probe.Frame {
	case frameTrailer:
		return nil, r.readTrailer(line)
	case frameChunk:
	default:
		return nil, fmt.Errorf("%w: unexpected frame %q after chunk %d", ErrArchiveIntegrity, probe.Frame, r.chunkIndex)
	}

	var frame ChunkFrame
	if err := json.Unmarshal(line, &frame); err != nil {
		return nil, fmt.Errorf("%w: decode chunk %d: %v", ErrArchiveIntegrity, r.chunkIndex+1, err)
	}
	r.chunkIndex++
	if frame.Index != r.chunkIndex {
		return nil, fmt.Errorf("%w: chunk states index %d, stream position %d", ErrArchiveIntegrity, frame.Index, r.chunkIndex)
	}
	if digest := payloadDigest(frame.Payload); digest != frame.PayloadDigest {
		return nil, &ChainBreak{Frame: "chunk payload", Index: frame.Index, Expected: frame.PayloadDigest, Actual: digest}
	}
	if len(frame.Payload) != frame.PayloadBytes {
		return nil, fmt.Errorf("%w: chunk %d states %d payload bytes, carries %d",
			ErrArchiveIntegrity, frame.Index, frame.PayloadBytes, len(frame.Payload))
	}
	r.chain = chainLink(r.chain, frame.Payload)
	if frame.Chain != r.chain {
		return nil, &ChainBreak{Frame: "chunk", Index: frame.Index, Expected: frame.Chain, Actual: r.chain}
	}
	records, err := splitRecords(frame.Payload)
	if err != nil {
		return nil, fmt.Errorf("%w: chunk %d payload: %v", ErrArchiveIntegrity, frame.Index, err)
	}
	if len(records) != frame.RecordCount {
		return nil, fmt.Errorf("%w: chunk %d states %d records, carries %d",
			ErrArchiveIntegrity, frame.Index, frame.RecordCount, len(records))
	}
	switch frame.Section {
	case SectionAuthority:
		r.authorityRecords += len(records)
	case SectionHistory:
		r.eventRecords += len(records)
	case SectionSeedBasis:
		r.seedBasisRecords += len(records)
	default:
		return nil, fmt.Errorf("%w: chunk %d declares unknown section %q", ErrArchiveSchema, frame.Index, frame.Section)
	}
	return &Chunk{Frame: frame, Records: records}, nil
}

func (r *Reader) readTrailer(line []byte) error {
	var trailer Trailer
	if err := json.Unmarshal(line, &trailer); err != nil {
		return fmt.Errorf("%w: decode trailer: %v", ErrArchiveIntegrity, err)
	}
	stated := trailer.TrailerDigest
	recomputed, err := trailerDigest(trailer)
	if err != nil {
		return err
	}
	if stated != recomputed {
		return &ChainBreak{Frame: frameTrailer, Index: trailer.ChunkCount, Expected: stated, Actual: recomputed}
	}
	if trailer.Chain != r.chain {
		return &ChainBreak{Frame: frameTrailer, Index: trailer.ChunkCount, Expected: trailer.Chain, Actual: r.chain}
	}
	if trailer.ChunkCount != r.chunkIndex {
		return fmt.Errorf("%w: trailer states %d chunks, stream carried %d", ErrArchiveIntegrity, trailer.ChunkCount, r.chunkIndex)
	}
	if trailer.AuthorityRecordCount != r.authorityRecords || trailer.EventCount != r.eventRecords {
		return fmt.Errorf("%w: trailer states %d authority and %d history records, stream carried %d and %d",
			ErrArchiveIntegrity, trailer.AuthorityRecordCount, trailer.EventCount, r.authorityRecords, r.eventRecords)
	}
	// Counted for the same reason the other two are: a lost seed-basis chunk
	// whose neighbours all chained cleanly would restore a workspace that is
	// silently weaker than the archive was built to reproduce.
	if trailer.SeedBasisCount != r.seedBasisRecords {
		return fmt.Errorf("%w: trailer states %d seed-basis records, stream carried %d",
			ErrArchiveIntegrity, trailer.SeedBasisCount, r.seedBasisRecords)
	}
	if r.header.Compaction.SeedBasisCount != r.seedBasisRecords {
		return fmt.Errorf("%w: header states %d seed-basis records, stream carried %d",
			ErrArchiveIntegrity, r.header.Compaction.SeedBasisCount, r.seedBasisRecords)
	}
	if r.header.Frontier.EventCount != trailer.EventCount {
		return fmt.Errorf("%w: header states an %d-event frontier, stream carried %d events",
			ErrArchiveIntegrity, r.header.Frontier.EventCount, trailer.EventCount)
	}
	r.trailer = trailer
	r.terminated = true
	return nil
}

// Trailer is the verified trailer. It is only populated once Next has returned
// nil, so a caller cannot mistake a truncated stream for a finished one.
func (r *Reader) Trailer() (Trailer, error) {
	if !r.terminated {
		return Trailer{}, ErrArchiveTruncated
	}
	return r.trailer, nil
}

// line reads one bounded frame, refusing an unterminated or oversized one.
func (r *Reader) line() ([]byte, error) {
	var buffer []byte
	for {
		fragment, err := r.source.ReadSlice('\n')
		r.bytesRead += int64(len(fragment))
		buffer = append(buffer, fragment...)
		if len(buffer) > maxFrameBytes {
			return nil, fmt.Errorf("%w: frame exceeds the %d-byte bound", ErrArchiveIntegrity, maxFrameBytes)
		}
		if err == nil {
			return bytes.TrimRight(buffer, "\n"), nil
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err == io.EOF {
			if len(bytes.TrimSpace(buffer)) == 0 {
				return nil, ErrArchiveTruncated
			}
			return nil, fmt.Errorf("%w: final frame is not newline terminated", ErrArchiveTruncated)
		}
		return nil, err
	}
}

func splitRecords(payload []byte) ([][]byte, error) {
	records := make([][]byte, 0, 8)
	for offset := 0; offset < len(payload); {
		end := bytes.IndexByte(payload[offset:], '\n')
		if end < 0 {
			return nil, fmt.Errorf("record %d is not newline terminated", len(records)+1)
		}
		records = append(records, payload[offset:offset+end])
		offset += end + 1
	}
	return records, nil
}
