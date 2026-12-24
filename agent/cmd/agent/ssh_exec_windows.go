package main

import (
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func launchSSHExec(home, command string, files [3]*os.File) (_ sshChild, err error) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return sshChild{}, err
	}
	path := filepath.Join(system, "cmd.exe")
	exe, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return sshChild{}, err
	}
	// /D disables AutoRun. /S /C strips just the enclosing pair of quotes.
	// Preserve command syntax and reject overlong cmd.exe lines before launch.
	args := `"` + path + `" /D /S /C "` + command + `"`
	if command == "" {
		args = `"` + path + `" /D /Q`
	}
	line, err := windows.UTF16FromString(args)
	if err != nil || len(line) > 8192 {
		return sshChild{}, windows.ERROR_INVALID_PARAMETER
	}
	dir, err := windows.UTF16PtrFromString(home)
	if err != nil {
		return sshChild{}, err
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return sshChild{}, err
	}
	defer func() {
		if err != nil {
			windows.CloseHandle(job)
		}
	}()
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return sshChild{}, err
	}
	// Inherit only this process's standard streams. No PTY conversion or
	// PowerShell pipeline participates in the binary data path.
	var handles [3]windows.Handle
	for i, file := range files {
		current := windows.CurrentProcess()
		if err := windows.DuplicateHandle(current, windows.Handle(file.Fd()), current, &handles[i], 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
			return sshChild{}, err
		}
		defer windows.CloseHandle(handles[i])
	}
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return sshChild{}, err
	}
	defer attrs.Delete()
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles)); err != nil {
		return sshChild{}, err
	}
	startup := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	startup.Flags = windows.STARTF_USESTDHANDLES
	startup.StdInput, startup.StdOutput, startup.StdErr = handles[0], handles[1], handles[2]
	var process windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW)
	if err := windows.CreateProcess(exe, &line[0], nil, nil, true, flags, nil, dir, &startup.StartupInfo, &process); err != nil {
		return sshChild{}, err
	}
	defer windows.CloseHandle(process.Thread)
	defer func() {
		if err != nil {
			windows.TerminateProcess(process.Process, 1)
			windows.CloseHandle(process.Process)
		}
	}()
	// No user code can run outside the kill-on-close job.
	if err := windows.AssignProcessToJobObject(job, process.Process); err != nil {
		return sshChild{}, err
	}
	if _, err := windows.ResumeThread(process.Thread); err != nil {
		return sshChild{}, err
	}
	return sshChild{
		kill: func() { _ = windows.CloseHandle(job) },
		wait: func() (uint32, error) {
			defer windows.CloseHandle(process.Process)
			if _, err := windows.WaitForSingleObject(process.Process, windows.INFINITE); err != nil {
				return 0, err
			}
			var status uint32
			err := windows.GetExitCodeProcess(process.Process, &status)
			return status, err
		},
	}, nil
}
