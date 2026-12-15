//go:build windows

package winpty

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	procThreadAttributePseudoConsole = 0x00020016
	extendedStartupInfoPresent       = 0x00080000
	createUnicodeEnvironment         = 0x00000400
)

var (
	kernel32                      = windows.NewLazySystemDLL("kernel32.dll")
	procCreatePseudoConsole       = kernel32.NewProc("CreatePseudoConsole")
	procResizePseudoConsole       = kernel32.NewProc("ResizePseudoConsole")
	procClosePseudoConsole        = kernel32.NewProc("ClosePseudoConsole")
	procUpdateProcThreadAttribute = kernel32.NewProc("UpdateProcThreadAttribute")
)

type conptySession struct {
	mu        sync.Mutex
	hpc       uintptr
	inFile    *os.File
	outFile   *os.File
	hProcess  windows.Handle
	closeOnce sync.Once
	done      chan struct{}
}

func packCoord(cols, rows int) uintptr {
	if cols < 1 {
		cols = 80
	}
	if cols > 500 {
		cols = 500
	}
	if rows < 1 {
		rows = 24
	}
	if rows > 200 {
		rows = 200
	}
	return uintptr(uint32(uint16(cols)) | (uint32(uint16(rows)) << 16))
}

func checkConPTYSupport() error {
	for _, proc := range []*windows.LazyProc{procCreatePseudoConsole, procResizePseudoConsole, procClosePseudoConsole, procUpdateProcThreadAttribute} {
		if err := proc.Find(); err != nil {
			return fmt.Errorf("ConPTY requires Windows 10 1809 or newer: %w", err)
		}
	}
	return nil
}

func startConPTY(ctx context.Context, opts StartOptions) (Session, error) {
	if err := checkConPTYSupport(); err != nil {
		return nil, err
	}

	var inRead, inWrite windows.Handle
	if err := windows.CreatePipe(&inRead, &inWrite, nil, 0); err != nil {
		return nil, fmt.Errorf("create input pipe: %w", err)
	}
	var outRead, outWrite windows.Handle
	if err := windows.CreatePipe(&outRead, &outWrite, nil, 0); err != nil {
		_ = windows.CloseHandle(inRead)
		_ = windows.CloseHandle(inWrite)
		return nil, fmt.Errorf("create output pipe: %w", err)
	}

	var hpc uintptr
	r1, _, callErr := procCreatePseudoConsole.Call(
		packCoord(opts.Cols, opts.Rows),
		uintptr(inRead),
		uintptr(outWrite),
		0,
		uintptr(unsafe.Pointer(&hpc)),
	)
	if r1 != 0 {
		_ = windows.CloseHandle(inRead)
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
		_ = windows.CloseHandle(outWrite)
		return nil, fmt.Errorf("CreatePseudoConsole failed: hresult=0x%x (%v)", r1, callErr)
	}

	// ConPTY holds its own references to the child-side pipe ends.
	_ = windows.CloseHandle(inRead)
	_ = windows.CloseHandle(outWrite)

	started := false
	defer func() {
		if !started {
			_ = windows.CloseHandle(outRead)
			_ = windows.CloseHandle(inWrite)
			_, _, _ = procClosePseudoConsole.Call(hpc)
		}
	}()

	attrList, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return nil, fmt.Errorf("allocate attribute list: %w", err)
	}
	defer attrList.Delete()

	ok, _, err := procUpdateProcThreadAttribute.Call(
		uintptr(unsafe.Pointer(attrList.List())),
		0,
		procThreadAttributePseudoConsole,
		hpc,
		unsafe.Sizeof(hpc),
		0,
		0,
	)
	if ok == 0 {
		return nil, fmt.Errorf("UpdateProcThreadAttribute failed: %w", err)
	}

	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	si.ProcThreadAttributeList = attrList.List()

	cmdPtr, err := windows.UTF16PtrFromString(opts.CommandLine)
	if err != nil {
		return nil, fmt.Errorf("encode command line: %w", err)
	}

	var workDirPtr *uint16
	if opts.WorkDir != "" {
		workDirPtr, err = windows.UTF16PtrFromString(opts.WorkDir)
		if err != nil {
			return nil, fmt.Errorf("encode work dir: %w", err)
		}
	}

	var envBlock *uint16
	flags := uint32(extendedStartupInfoPresent)
	if len(opts.Env) > 0 {
		buf := createEnvBlock(opts.Env)
		envBlock = &buf[0]
		flags |= createUnicodeEnvironment
	}

	var pi windows.ProcessInformation
	if err := windows.CreateProcess(
		nil,
		cmdPtr,
		nil,
		nil,
		false,
		flags,
		envBlock,
		workDirPtr,
		&si.StartupInfo,
		&pi,
	); err != nil {
		return nil, fmt.Errorf("CreateProcess failed: %w", err)
	}
	started = true
	_ = windows.CloseHandle(pi.Thread)

	sess := &conptySession{
		hpc:      hpc,
		inFile:   os.NewFile(uintptr(inWrite), "conpty-in"),
		outFile:  os.NewFile(uintptr(outRead), "conpty-out"),
		hProcess: pi.Process,
		done:     make(chan struct{}),
	}

	if ctx != nil && ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				_ = sess.Close()
			case <-sess.done:
			}
		}()
	}

	return sess, nil
}

func createEnvBlock(env []string) []uint16 {
	entries := make([]string, 0, len(env))
	for _, entry := range env {
		if entry == "" || strings.IndexByte(entry, 0) >= 0 {
			continue
		}
		entries = append(entries, entry)
	}
	if len(entries) == 0 {
		return []uint16{0, 0}
	}
	// Windows CreateProcess with CREATE_UNICODE_ENVIRONMENT expects variables
	// sorted case-insensitively by name.
	sort.Slice(entries, func(i, j int) bool {
		ki, _, _ := strings.Cut(entries[i], "=")
		kj, _, _ := strings.Cut(entries[j], "=")
		return strings.ToUpper(ki) < strings.ToUpper(kj)
	})
	var out []uint16
	for _, entry := range entries {
		out = append(out, utf16.Encode([]rune(entry))...)
		out = append(out, 0)
	}
	out = append(out, 0)
	return out
}

func (s *conptySession) Read(p []byte) (int, error) {
	return s.outFile.Read(p)
}

func (s *conptySession) Write(p []byte) (int, error) {
	return s.inFile.Write(p)
}

func (s *conptySession) Resize(cols, rows int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hpc == 0 {
		return errors.New("pty closed")
	}
	r1, _, callErr := procResizePseudoConsole.Call(s.hpc, packCoord(cols, rows))
	if r1 != 0 {
		return fmt.Errorf("ResizePseudoConsole failed: hresult=0x%x (%v)", r1, callErr)
	}
	return nil
}

func (s *conptySession) Close() error {
	s.closeOnce.Do(func() {
		defer close(s.done)
		// Before Windows 11 24H2, ClosePseudoConsole blocks while flushing
		// terminal output. The disconnected client no longer drains the pipe.
		_ = s.outFile.Close()
		_ = s.inFile.Close()

		s.mu.Lock()
		hpc := s.hpc
		s.hpc = 0
		s.mu.Unlock()
		_, _, _ = procClosePseudoConsole.Call(hpc)

		if event, err := windows.WaitForSingleObject(s.hProcess, 1500); err == nil && event == uint32(windows.WAIT_TIMEOUT) {
			_ = windows.TerminateProcess(s.hProcess, 1)
		}
		_ = windows.CloseHandle(s.hProcess)
	})
	return nil
}
