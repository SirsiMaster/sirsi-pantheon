package main

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/brain"
	"github.com/SirsiMaster/sirsi-pantheon/internal/output"
	"github.com/SirsiMaster/sirsi-pantheon/internal/seba"
)

var (
	benchBlocks int
	benchSize   int
)

// benchMaxBytes bounds blocks*size so the generated data fits in memory.
const benchMaxBytes = 4 << 30

var benchmarkCmd = &cobra.Command{
	Use:   "benchmark",
	Short: "Run classifier vs Metal vs CPU performance benchmarks",
	Long: `𓈗 Pantheon Benchmark — Hardware Acceleration Comparison

Runs inference and hashing benchmarks across the compute paths present:
  • Classifier: file classification via brain.GetClassifier (CoreML when a
    compiled model is installed, otherwise Spotlight/heuristic). The row names
    the backend that actually served the requests; ANE placement is unverified.
  • Metal GPU: Parallel SHA-256 hashing via Metal compute shaders. Reported as
    unavailable, with no timing, when this build or host has no Metal GPU.
  • CPU: Pure Go stdlib baseline

Every hash result is compared with the sequential CPU hashes. A wrong hash, a
wrong hash count, or a backend that fails makes the command exit non-zero.

  sirsi benchmark                    Run with defaults (1000 blocks × 4KB)
  sirsi benchmark --blocks 5000      Custom block count
  sirsi benchmark --size 65536       Custom block size (bytes)`,
	RunE: runBenchmark,
}

func init() {
	benchmarkCmd.Flags().IntVar(&benchBlocks, "blocks", 1000, "Number of data blocks to hash (>= 1)")
	benchmarkCmd.Flags().IntVar(&benchSize, "size", 4096, "Size of each block in bytes (>= 1)")
}

// validateBenchFlags refuses values that would divide by zero, hash nothing,
// or exhaust memory.
func validateBenchFlags(blocks, size int) error {
	switch {
	case blocks < 1:
		return fmt.Errorf("--blocks must be at least 1, got %d", blocks)
	case size < 1:
		return fmt.Errorf("--size must be at least 1 byte, got %d", size)
	case size > benchMaxBytes/blocks:
		return fmt.Errorf("--blocks %d × --size %d exceeds the %s limit", blocks, size, benchFormatSize(benchMaxBytes))
	}
	return nil
}

// verifyHashes compares got against want. It returns the Verify cell text and
// whether every hash matched; a count mismatch is never a match.
func verifyHashes(got, want [][32]byte) (string, bool) {
	if len(got) != len(want) {
		return fmt.Sprintf("✗ mismatch: %d hashes, want %d", len(got), len(want)), false
	}
	for i := range want {
		if got[i] != want[i] {
			return fmt.Sprintf("✗ mismatch at block %d", i), false
		}
	}
	return "✓ match", true
}

// metalVerdict turns what happened on the Metal path into row text and a
// pass/fail. deviceOK is whether this build and host have a Metal GPU; when it
// is false the GPU path is not run (the non-Metal build of MetalHashBatch is a
// CPU fallback and must not be reported as a GPU). A failed run is a failure;
// absent hardware is not.
func metalVerdict(deviceOK bool, runErr error, got, want [][32]byte) (engine, verify string, ran, ok bool) {
	switch {
	case !deviceOK:
		return "unavailable (no Metal GPU in this build/host)", "— not run", false, true
	case runErr != nil:
		return fmt.Sprintf("metal-gpu (failed: %v)", runErr), "✗ failed", false, false
	}
	verify, ok = verifyHashes(got, want)
	return "metal-gpu", verify, true, ok
}

// classifierLabel names only the backends that served requests. CoreML is
// ANE-eligible but CoreML chooses the compute unit, so placement is unverified.
func classifierLabel(served map[string]int) string {
	if len(served) == 0 {
		return "none served"
	}
	names := make([]string, 0, len(served))
	for n := range served {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, n := range names {
		parts[i] = fmt.Sprintf("%s ×%d", n, served[n])
		if n == "coreml-ane" {
			parts[i] += " (ANE placement unverified)"
		}
	}
	return strings.Join(parts, ", ")
}

// benchRate returns MB/s, tolerating a zero duration.
func benchRate(bytes int, d time.Duration) float64 {
	return float64(bytes) / maxDur(d).Seconds() / (1024 * 1024)
}

func runBenchmark(cmd *cobra.Command, _ []string) error {
	if err := validateBenchFlags(benchBlocks, benchSize); err != nil {
		return err
	}
	cmd.SilenceUsage = true

	start := time.Now()
	output.Banner()
	output.Header("Benchmark — Classifier / Metal / CPU")

	// failures collects every defect; reported after the tables print.
	var failures []string

	// ── Hardware Detection ──────────────────────────────────────────
	profile := seba.DetectAccelerators()
	hw, _ := seba.DetectHardware()

	cpuModel := "unknown"
	if hw != nil {
		cpuModel = hw.CPUModel
	}

	// Detected hardware, not proof of what the benchmark used.
	output.Dashboard(map[string]string{
		"CPU":    cpuModel,
		"Cores":  fmt.Sprintf("%d", runtime.NumCPU()),
		"Metal":  fmt.Sprintf("%v detected (GPU cores: %d)", profile.HasMetal, profile.GPUCores),
		"ANE":    fmt.Sprintf("%v detected (cores: %d)", profile.HasANE, profile.ANECores),
		"Blocks": fmt.Sprintf("%d × %s", benchBlocks, benchFormatSize(benchSize)),
		"Total":  benchFormatSize(benchBlocks * benchSize),
	})

	// ── Generate test data ──────────────────────────────────────────
	output.Info("Generating %d random blocks (%s each)...", benchBlocks, benchFormatSize(benchSize))
	blocks := make([][]byte, benchBlocks)
	for i := range blocks {
		blocks[i] = make([]byte, benchSize)
		if _, err := rand.Read(blocks[i]); err != nil {
			return fmt.Errorf("generate test data: %w", err)
		}
	}
	totalBytes := benchBlocks * benchSize

	// ── Benchmark: CPU Sequential SHA-256 ───────────────────────────
	output.Info("Running CPU sequential SHA-256...")
	cpuSeqStart := time.Now()
	cpuSeqHashes := make([][32]byte, len(blocks))
	for i, b := range blocks {
		cpuSeqHashes[i] = sha256.Sum256(b)
	}
	cpuSeqDur := time.Since(cpuSeqStart)

	// ── Benchmark: CPU Parallel SHA-256 ─────────────────────────────
	output.Info("Running CPU parallel SHA-256 (%d goroutines)...", runtime.NumCPU())
	cpuParStart := time.Now()
	cpuParHashes := make([][32]byte, len(blocks))
	var wg sync.WaitGroup
	sem := make(chan struct{}, runtime.NumCPU())
	for i, b := range blocks {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, data []byte) {
			defer wg.Done()
			defer func() { <-sem }()
			cpuParHashes[idx] = sha256.Sum256(data)
		}(i, b)
	}
	wg.Wait()
	cpuParDur := time.Since(cpuParStart)
	parVerify, parOK := verifyHashes(cpuParHashes, cpuSeqHashes)
	if !parOK {
		failures = append(failures, "CPU parallel: "+parVerify)
	}

	// ── Benchmark: Metal GPU SHA-256 ────────────────────────────────
	// The darwin+cgo MetalHashBatch has no CPU fallback (it errors instead);
	// the other build silently hashes on the CPU. MetalShaderAvailable is true
	// only for the former on a host with a Metal device, so it gates the run.
	output.Info("Running Metal GPU SHA-256...")
	deviceOK := (&seba.MetalAccelerator{}).MetalShaderAvailable()
	var metalHashes [][32]byte
	var metalErr error
	var metalDur time.Duration
	if deviceOK {
		// First run includes shader compilation; time the second.
		if _, metalErr = seba.MetalHashBatch(blocks); metalErr == nil {
			metalStart := time.Now()
			metalHashes, metalErr = seba.MetalHashBatch(blocks)
			metalDur = time.Since(metalStart)
		}
	}
	metalEngine, metalVerify, metalRan, metalOK := metalVerdict(deviceOK, metalErr, metalHashes, cpuSeqHashes)
	if !metalOK {
		failures = append(failures, "Metal GPU: "+metalVerify+" ("+metalEngine+")")
	}
	if !deviceOK {
		output.Warn("Metal GPU unavailable; not run")
	}

	// ── Benchmark: Classifier inference ─────────────────────────────
	output.Info("Running classifier benchmark...")
	classAttempts := 0
	classServed := map[string]int{}
	classified := 0
	var classDur time.Duration
	classNote := "—"

	classifier, cerr := brain.GetClassifier()
	switch {
	case cerr != nil:
		classNote = "unavailable: " + cerr.Error()
		failures = append(failures, "classifier: "+cerr.Error())
	default:
		if lerr := classifier.Load(""); lerr != nil {
			classNote = "load failed: " + lerr.Error()
			failures = append(failures, "classifier load: "+lerr.Error())
		} else {
			testPaths := generateTestPaths(100)
			classAttempts = len(testPaths)
			classStart := time.Now()
			var classErrs []error
			for _, p := range testPaths {
				c, err := classifier.Classify(p)
				if err != nil {
					classErrs = append(classErrs, err)
					continue
				}
				classified++
				classServed[c.ModelUsed]++
			}
			classDur = time.Since(classStart)
			if len(classErrs) > 0 {
				classNote = fmt.Sprintf("%d/%d failed", len(classErrs), classAttempts)
				failures = append(failures, "classifier: "+classErrs[0].Error()+" ("+classNote+")")
			}
		}
		_ = classifier.Close()
	}

	// ── Results Table ───────────────────────────────────────────────
	hashRows := [][]string{
		{"CPU Sequential", "go-sha256", cpuSeqDur.Round(time.Microsecond).String(),
			fmt.Sprintf("%.1f MB/s", benchRate(totalBytes, cpuSeqDur)), "1.00x", "baseline"},
		{"CPU Parallel", fmt.Sprintf("go-sha256 ×%d", runtime.NumCPU()),
			cpuParDur.Round(time.Microsecond).String(),
			fmt.Sprintf("%.1f MB/s", benchRate(totalBytes, cpuParDur)),
			fmt.Sprintf("%.2fx", maxDur(cpuSeqDur).Seconds()/maxDur(cpuParDur).Seconds()), parVerify},
	}
	if metalRan {
		hashRows = append(hashRows, []string{"Metal GPU", metalEngine,
			metalDur.Round(time.Microsecond).String(),
			fmt.Sprintf("%.1f MB/s", benchRate(totalBytes, metalDur)),
			fmt.Sprintf("%.2fx", maxDur(cpuSeqDur).Seconds()/maxDur(metalDur).Seconds()), metalVerify})
	} else {
		hashRows = append(hashRows, []string{"Metal GPU", metalEngine, "—", "—", "—", metalVerify})
	}

	output.Table(
		[]string{"Backend", "Engine", "Duration", "Throughput", "Speedup", "Verify"},
		hashRows,
	)

	// Inference results
	inferRow := []string{"Classifier", classifierLabel(classServed), "—", "—", "—", classNote}
	if classified > 0 {
		inferRow = []string{"Classifier", classifierLabel(classServed),
			classDur.Round(time.Microsecond).String(),
			fmt.Sprintf("%d files", classified),
			fmt.Sprintf("%.1f files/s", float64(classified)/maxDur(classDur).Seconds()),
			classNote}
	}
	output.Table(
		[]string{"Backend", "Engine", "Duration", "Classified", "Rate", "Notes"},
		[][]string{inferRow},
	)

	output.Footer(time.Since(start))
	return benchError(failures)
}

// benchError is the command's exit verdict: nil only when nothing failed.
func benchError(failures []string) error {
	if len(failures) == 0 {
		return nil
	}
	return fmt.Errorf("benchmark verification failed: %s", strings.Join(failures, "; "))
}

// generateTestPaths creates synthetic file paths for classification benchmarking.
func generateTestPaths(n int) []string {
	extensions := []string{
		".go", ".py", ".js", ".log", ".tmp", ".jpg", ".zip", ".yaml",
		".sqlite", ".onnx", ".DS_Store", ".cache", ".csv", ".mp4",
	}
	paths := make([]string, n)
	for i := range paths {
		ext := extensions[i%len(extensions)]
		paths[i] = fmt.Sprintf("/tmp/bench/file_%04d%s", i, ext)
	}
	return paths
}

func benchFormatSize(bytes int) string {
	switch {
	case bytes >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(bytes)/(1024*1024))
	case bytes >= 1024:
		return fmt.Sprintf("%.1f KB", float64(bytes)/1024)
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

func maxDur(d time.Duration) time.Duration {
	if d < time.Microsecond {
		return time.Microsecond
	}
	return d
}
