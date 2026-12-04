package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var createPseudoConsole = windows.NewLazySystemDLL("kernel32.dll").NewProc("CreatePseudoConsole")

type terminalPTY struct {
	mu        sync.Mutex
	console   windows.Handle
	job       windows.Handle
	output    *os.File
	input     chan []byte
	closing   chan struct{}
	inputDone chan struct{}
	exit      chan int32
}

func startTerminalPTY(shell string, cols, rows int, _ bool) (*terminalPTY, error) {
	if err := createPseudoConsole.Find(); err != nil {
		return nil, errors.New("此 Windows 版本不支持 ConPTY")
	}
	if !validConsoleSize(cols, rows) {
		return nil, errors.New("终端尺寸无效")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("获取终端 HOME 失败: %w", err)
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}

	var args []string
	var history string
	switch strings.ToLower(shell) {
	case "", "powershell", "powershell.exe":
		history, err = os.MkdirTemp("", "opscairn-tty-")
		if err != nil {
			return nil, err
		}
		init := "try { if (Get-Module -ListAvailable PSReadLine) {" +
			" Import-Module PSReadLine -ErrorAction Stop;" +
			" Set-PSReadLineOption -HistorySaveStyle SaveNothing -HistorySavePath '" +
			strings.ReplaceAll(filepath.Join(history, "history.txt"), "'", "''") +
			"' -ErrorAction Stop } } catch { Write-Error 'Cannot isolate terminal history'; exit 125 }"
		args = []string{filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoLogo", "-NoProfile", "-NoExit", "-Command", init}
	case "cmd", "cmd.exe":
		args = []string{filepath.Join(system, "cmd.exe"), "/D"}
	default:
		return nil, errors.New("Windows 终端支持 powershell 和 cmd")
	}

	s, err := launchConPTY(home, args, cols, rows, history)
	if err != nil && history != "" {
		_ = os.RemoveAll(history)
	}
	return s, err
}

func launchConPTY(home string, args []string, cols, rows int, history string) (_ *terminalPTY, err error) {
	inRead, inWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer inRead.Close()
	defer func() {
		if err != nil {
			inWrite.Close()
		}
	}()

	outRead, outWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer outWrite.Close()

	var console windows.Handle
	defer func() {
		if err != nil {
			outRead.Close()
			if console != 0 {
				windows.ClosePseudoConsole(console)
			}
		}
	}()
	if err := windows.CreatePseudoConsole(windows.Coord{X: int16(cols), Y: int16(rows)}, windows.Handle(inRead.Fd()), windows.Handle(outWrite.Fd()), 0, &console); err != nil {
		return nil, fmt.Errorf("启动 ConPTY 失败: %w", err)
	}

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			windows.CloseHandle(job)
		}
	}()
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return nil, err
	}

	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return nil, err
	}
	defer attrs.Delete()
	// HPCON itself is passed by value to UpdateProcThreadAttribute.
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&console)), unsafe.Sizeof(console)); err != nil {
		return nil, err
	}
	startup := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	// Explicit null standard handles let the console supply its own handles,
	// even when the Agent itself was started with redirected stdio.
	startup.Flags = windows.STARTF_USESTDHANDLES
	executable, err := windows.UTF16PtrFromString(args[0])
	if err != nil {
		return nil, err
	}
	command, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		return nil, err
	}
	directory, err := windows.UTF16PtrFromString(home)
	if err != nil {
		return nil, err
	}
	var process windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_SUSPENDED)
	if err := windows.CreateProcess(executable, command, nil, nil, false, flags, nil, directory, &startup.StartupInfo, &process); err != nil {
		return nil, fmt.Errorf("启动 Windows Shell 失败: %w", err)
	}
	defer windows.CloseHandle(process.Thread)
	defer func() {
		if err != nil {
			windows.TerminateProcess(process.Process, 1)
			windows.CloseHandle(process.Process)
		}
	}()
	if err := windows.AssignProcessToJobObject(job, process.Process); err != nil {
		return nil, err
	}
	if _, err := windows.ResumeThread(process.Thread); err != nil {
		return nil, err
	}

	s := &terminalPTY{
		console: console, job: job, output: outRead,
		input: make(chan []byte, 16), closing: make(chan struct{}), inputDone: make(chan struct{}), exit: make(chan int32, 1),
	}
	go s.writeConsole(inWrite)
	go s.waitConsole(process.Process, history)
	return s, nil
}

func (s *terminalPTY) writeConsole(in *os.File) {
	defer in.Close()
	for {
		select {
		case <-s.inputDone:
			return
		case data := <-s.input:
			if _, err := in.Write(data); err != nil {
				s.close()
				return
			}
		}
	}
}

func (s *terminalPTY) waitConsole(process windows.Handle, history string) {
	exit := uint32(1)
	if _, err := windows.WaitForSingleObject(process, windows.INFINITE); err == nil {
		_ = windows.GetExitCodeProcess(process, &exit)
	}
	windows.CloseHandle(process)
	s.mu.Lock()
	console := s.console
	s.console = 0
	s.stopLocked()
	s.mu.Unlock()

	// Windows 10 may write a final frame while closing ConPTY. The terminal
	// pump keeps reading independently until the output pipe is closed.
	windows.ClosePseudoConsole(console)
	if history != "" {
		_ = os.RemoveAll(history)
	}
	s.exit <- int32(exit)
}

func (s *terminalPTY) writeInput(data []byte) error {
	select {
	case <-s.inputDone:
		return os.ErrClosed
	case s.input <- data:
		return nil
	default:
		s.close()
		return errors.New("终端输入队列已满")
	}
}

func validConsoleSize(cols, rows int) bool {
	return cols >= 1 && cols <= 1000 && rows >= 1 && rows <= 1000
}

func (s *terminalPTY) resize(cols, rows int) error {
	if !validConsoleSize(cols, rows) {
		return errors.New("终端尺寸无效")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.console == 0 || s.job == 0 {
		return os.ErrClosed
	}
	return windows.ResizePseudoConsole(s.console, windows.Coord{X: int16(cols), Y: int16(rows)})
}

func (s *terminalPTY) Read(buf []byte) (int, error)   { return s.output.Read(buf) }
func (s *terminalPTY) outputStopped() <-chan struct{} { return s.closing }

func (s *terminalPTY) finish() int32 {
	_ = s.output.Close()
	s.close()
	return <-s.exit
}

func (s *terminalPTY) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job != 0 {
		close(s.closing)
		s.stopLocked()
	}
}

func (s *terminalPTY) stopLocked() {
	if s.job != 0 {
		close(s.inputDone)
		windows.CloseHandle(s.job)
		s.job = 0
	}
}
