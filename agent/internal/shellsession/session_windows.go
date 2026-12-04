package shellsession

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

//go:embed session_windows.ps1
var powerShellWorker string

func Open(lifetime context.Context, cwd string) (_ *Session, err error) {
	if lifetime.Err() != nil || !filepath.IsAbs(cwd) || strings.ContainsRune(cwd, 0) {
		return nil, ErrInvalid
	}
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return nil, ErrInvalid
	}
	s, err := newSession()
	if err != nil {
		return nil, err
	}
	input, stdin, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer input.Close()
	s.stdin = stdin
	defer func() {
		if err != nil {
			stdin.Close()
			s.closeReaders()
		}
	}()
	nullInput, err := os.Open(os.DevNull)
	if err != nil {
		return nil, err
	}
	defer nullInput.Close()
	out, output, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer output.Close()
	s.readers = append(s.readers, out)
	errout, errOutput, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer errOutput.Close()
	s.readers = append(s.readers, errout)
	s.stdout, s.stderr = bufio.NewReader(out), bufio.NewReader(errout)
	s.controlFromStdout = true
	s.commandFrame = func(marker, command string) string {
		return strings.Trim(marker, "\x00") + " " + base64.StdEncoding.EncodeToString([]byte(command)) + "\n"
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
	process, err := launchPowerShell(cwd, job, [4]*os.File{nullInput, output, errOutput, input})
	if err != nil {
		return nil, fmt.Errorf("start Windows PowerShell: %w", err)
	}
	var forced atomic.Bool
	s.terminate = func() {
		forced.Store(true)
		_ = windows.CloseHandle(job)
	}
	s.watchProcess(lifetime, func() (int, bool) {
		defer windows.CloseHandle(process)
		if status, err := windows.WaitForSingleObject(process, windows.INFINITE); err != nil || status != windows.WAIT_OBJECT_0 {
			return -1, false
		}
		var code uint32
		if err := windows.GetExitCodeProcess(process, &code); err != nil || forced.Load() {
			return -1, false
		}
		return int(code), true
	})
	return s, nil
}

func launchPowerShell(cwd string, job windows.Handle, streams [4]*os.File) (_ windows.Handle, err error) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return 0, err
	}
	executablePath := filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe")
	executable, err := windows.UTF16PtrFromString(executablePath)
	if err != nil {
		return 0, err
	}
	directory, err := windows.UTF16PtrFromString(cwd)
	if err != nil {
		return 0, err
	}
	var handles [4]windows.Handle
	for i, file := range streams {
		current := windows.CurrentProcess()
		if err := windows.DuplicateHandle(current, windows.Handle(file.Fd()), current, &handles[i], 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
			return 0, err
		}
		defer windows.CloseHandle(handles[i])
	}
	// The request reader uses an extra handle. PowerShell and programs
	// run from it receive EOF on ordinary stdin.
	worker := "$__opscairn_dispatchHandle=" + strconv.FormatUint(uint64(handles[3]), 10) + ";\n" + powerShellWorker
	args := []string{executablePath, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", worker}
	command, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		return 0, err
	}
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return 0, err
	}
	defer attrs.Delete()
	// Only the pipes for this session may be inherited, even if another
	// session starts concurrently.
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles)); err != nil {
		return 0, err
	}
	startup := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	startup.Flags = windows.STARTF_USESTDHANDLES
	startup.StdInput, startup.StdOutput, startup.StdErr = handles[0], handles[1], handles[2]
	var process windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW)
	if err := windows.CreateProcess(executable, command, nil, nil, true, flags, nil, directory, &startup.StartupInfo, &process); err != nil {
		return 0, err
	}
	defer windows.CloseHandle(process.Thread)
	defer func() {
		if err != nil {
			windows.TerminateProcess(process.Process, 1)
			windows.CloseHandle(process.Process)
		}
	}()
	// Assign before any code runs so that cancellation and Agent exit also
	// terminate child processes owned by the session.
	if err := windows.AssignProcessToJobObject(job, process.Process); err != nil {
		return 0, err
	}
	if _, err := windows.ResumeThread(process.Thread); err != nil {
		return 0, err
	}
	return process.Process, nil
}
