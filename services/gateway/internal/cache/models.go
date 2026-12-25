package cache

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"

	ort "github.com/yalue/onnxruntime_go"

	"tomato/gateway/internal/cpu"
)

// Models finds and checks look-alike questions. Embed is a table of word
// vectors (potion-base-8M): microseconds, and good enough to find candidates.
// Same is a small transformer trained on duplicate questions; it decides.
type Models struct {
	words   *wordPiece
	vectors []int8 // scaled by the largest weight
	dim     int

	pairs   *bytePair
	session *ort.DynamicAdvancedSession
	turn    chan struct{} // one judgement at a time keeps memory and CPU bounded
}

const maxPairTokens = 128 // longer questions are too rich to call the same

// LoadModels reads embed.safetensors, embed.json, judge.onnx, judge.bin, judge.json and
// libonnxruntime.so from dir.
func LoadModels(dir string) (*Models, error) {
	m := &Models{turn: make(chan struct{}, 1)}
	var err error
	if m.words, err = newWordPiece(filepath.Join(dir, "embed.json")); err != nil {
		return nil, err
	}
	if m.vectors, m.dim, err = readVectors(filepath.Join(dir, "embed.safetensors")); err != nil {
		return nil, err
	}
	if m.pairs, err = newBytePair(filepath.Join(dir, "judge.json")); err != nil {
		return nil, err
	}
	ort.SetSharedLibraryPath(filepath.Join(dir, "libonnxruntime.so"))
	if err = ort.InitializeEnvironment(); err != nil {
		return nil, err
	}
	opt, err := ort.NewSessionOptions()
	if err != nil {
		return nil, err
	}
	defer func() { _ = opt.Destroy() }()
	if err = errors.Join(opt.SetIntraOpNumThreads(cpu.Threads()), opt.SetCpuMemArena(false), opt.SetMemPattern(false),
		// The weights stay in their file and are read as needed; repacking them
		// would hold a second copy in memory.
		opt.AddSessionConfigEntry("session.disable_prepacking", "1")); err != nil {
		return nil, err
	}
	m.session, err = ort.NewDynamicAdvancedSession(filepath.Join(dir, "judge.onnx"), []string{"input_ids", "attention_mask"}, []string{"logits"}, opt)
	if err != nil {
		return nil, err
	}
	// A quick check that the parts belong together.
	good, err := m.Same("How do I cancel an order?", "How can I cancel my order?", 0)
	if err != nil {
		return nil, err
	}
	if bad, _ := m.Same("How do I cancel an order?", "What is the capital of France?", 0); good < 0.5 || bad > 0.5 {
		return nil, fmt.Errorf("the question model gives nonsense (%.2f, %.2f)", good, bad)
	}
	return m, nil
}

func readVectors(path string) ([]int8, int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	if len(b) < 8 || binary.LittleEndian.Uint64(b) > uint64(len(b)-8) {
		return nil, 0, errors.New("embedding file is damaged")
	}
	n := 8 + int(binary.LittleEndian.Uint64(b))
	var head struct {
		E struct {
			Type    string `json:"dtype"`
			Shape   [2]int `json:"shape"`
			Offsets [2]int `json:"data_offsets"`
		} `json:"embeddings"`
	}
	if err := json.Unmarshal(b[8:n], &head); err != nil {
		return nil, 0, err
	}
	e := head.E
	data := b[n:]
	if e.Type != "F32" || e.Offsets[1] > len(data) || e.Offsets[1]-e.Offsets[0] != 4*e.Shape[0]*e.Shape[1] {
		return nil, 0, errors.New("embedding file has an unexpected layout")
	}
	data = data[e.Offsets[0]:e.Offsets[1]]
	at := func(i int) float64 { return float64(math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))) }
	out, largest := make([]int8, len(data)/4), 0.0
	for i := range out {
		largest = max(largest, math.Abs(at(i)))
	}
	for i := range out {
		out[i] = int8(math.Round(at(i) / largest * 127))
	}
	return out, e.Shape[1], nil
}

// Embed returns a unit vector scaled to int8, or nil if no word is known.
func (m *Models) Embed(s string) []byte {
	sum := make([]float64, m.dim)
	n := 0
	for _, id := range m.words.encode(s) {
		if (id+1)*m.dim > len(m.vectors) {
			continue
		}
		for i, x := range m.vectors[id*m.dim : (id+1)*m.dim] {
			sum[i] += float64(x)
		}
		n++
	}
	size := 0.0
	for _, x := range sum {
		size += x * x
	}
	if n == 0 || size == 0 {
		return nil
	}
	size = math.Sqrt(size)
	out := make([]byte, m.dim)
	for i, x := range sum {
		out[i] = byte(int8(math.Round(x / size * 127)))
	}
	return out
}

// Similarity is the cosine of two vectors from Embed.
func Similarity(a, b []byte) float64 {
	if len(a) != len(b) {
		return 0
	}
	var dot, aa, bb float64
	for i := range a {
		x, y := float64(int8(a[i])), float64(int8(b[i]))
		dot, aa, bb = dot+x*y, aa+x*x, bb+y*y
	}
	if aa == 0 || bb == 0 {
		return 0
	}
	return dot / math.Sqrt(aa*bb)
}

var errBusy = errors.New("the question model is busy")

// Same is the probability that one answer serves both questions. It asks both
// ways round and keeps the lower answer, stopping early once that is below
// enough. If another judgement is running it gives up at once: under load a
// miss is better than a queue.
func (m *Models) Same(a, b string, enough float64) (float64, error) {
	x, y := m.pairs.encode(a), m.pairs.encode(b)
	if len(x)+len(y)+4 > maxPairTokens {
		return 0, nil
	}
	select {
	case m.turn <- struct{}{}:
		defer func() { <-m.turn }()
	default:
		return 0, errBusy
	}
	p, err := m.judge(x, y)
	if err != nil || p < enough {
		return p, err
	}
	q, err := m.judge(y, x)
	return min(p, q), err
}

func (m *Models) judge(x, y []int64) (float64, error) {
	ids := make([]int64, 0, len(x)+len(y)+4) // <s> x </s></s> y </s>
	ids = append(ids, 0)
	ids = append(ids, x...)
	ids = append(ids, 2, 2)
	ids = append(ids, y...)
	ids = append(ids, 2)
	mask := make([]int64, len(ids))
	for i := range mask {
		mask[i] = 1
	}
	shape := ort.NewShape(1, int64(len(ids)))
	in, err := ort.NewTensor(shape, ids)
	if err != nil {
		return 0, err
	}
	defer func() { _ = in.Destroy() }()
	att, err := ort.NewTensor(shape, mask)
	if err != nil {
		return 0, err
	}
	defer func() { _ = att.Destroy() }()
	out, err := ort.NewEmptyTensor[float32](ort.NewShape(1, 1))
	if err != nil {
		return 0, err
	}
	defer func() { _ = out.Destroy() }()
	if err := m.session.Run([]ort.Value{in, att}, []ort.Value{out}); err != nil {
		return 0, err
	}
	return 1 / (1 + math.Exp(-float64(out.GetData()[0]))), nil
}
