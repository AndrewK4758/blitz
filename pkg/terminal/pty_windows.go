// Copyright 2026 Retail Cortex
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

//go:build windows

package terminal

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// conPTY is a shell in a Windows pseudo console (ConPTY, TRM-50), in a job
// object of its own so that what it starts ends with it.
type conPTY struct {
	in      *os.File // the console's input: what's typed
	out     *os.File // the console's output: what's shown
	console windows.Handle
	process windows.Handle
	job     windows.Handle

	consoleOnce, closeOnce sync.Once
}

// startPTY starts shell attached to a new pseudo console of cols×rows.
func startPTY(shell string, args []string, dir string, env []string, cols, rows uint16) (process, error) {
	path, err := exec.LookPath(shell)
	if err != nil {
		return nil, err
	}
	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		return nil, err
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inW)
		return nil, err
	}
	var console windows.Handle
	err = windows.CreatePseudoConsole(coord(cols, rows), inR, outW, 0, &console)
	// The console keeps its own copies of its ends.
	windows.CloseHandle(inR)
	windows.CloseHandle(outW)
	if err != nil {
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		if errors.Is(err, windows.ERROR_PROC_NOT_FOUND) { // Windows before 10 1809
			return nil, ErrUnsupported
		}
		return nil, err
	}
	p := &conPTY{in: os.NewFile(uintptr(inW), "conpty-in"), out: os.NewFile(uintptr(outR), "conpty-out"), console: console}
	if err := p.spawn(path, args, dir, env); err != nil {
		_ = p.Close()
		return nil, err
	}
	return p, nil
}

// spawn starts the shell, suspended until it's in its job.
func (p *conPTY) spawn(path string, args []string, dir string, env []string) error {
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return err
	}
	defer attrs.Delete()
	// The attribute's value is the console handle itself, not a pointer to it.
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&p.console)), unsafe.Sizeof(p.console)); err != nil {
		return err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	// No standard handles: without this a shell of a service whose own are
	// redirected would write there, not to the console.
	si.Flags = windows.STARTF_USESTDHANDLES
	app, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{path}, args...)))
	if err != nil {
		return err
	}
	var cwd *uint16
	if dir != "" {
		if cwd, err = windows.UTF16PtrFromString(dir); err != nil {
			return err
		}
	}
	block, err := envBlock(env)
	if err != nil {
		return err
	}
	if p.job, err = killOnCloseJob(); err != nil {
		return err
	}
	var pi windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_SUSPENDED)
	if err := windows.CreateProcess(app, line, nil, nil, false, flags, &block[0], cwd, &si.StartupInfo, &pi); err != nil {
		return err
	}
	defer windows.CloseHandle(pi.Thread)
	p.process = pi.Process
	if err := windows.AssignProcessToJobObject(p.job, pi.Process); err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		return err
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		_ = windows.TerminateJobObject(p.job, 1)
		return err
	}
	return nil
}

// killOnCloseJob is a job object whose processes end when it's closed.
func killOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// envBlock is env as CreateProcess takes it: each NAME=value, sorted by
// name ignoring case and the last of each name kept, each ended by a NUL,
// and the block by another.
func envBlock(env []string) ([]uint16, error) {
	byName := map[string]string{}
	for _, kv := range env {
		name, _, _ := strings.Cut(kv[min(1, len(kv)):], "=") // a name may start with "=" (=C:)
		byName[strings.ToUpper(kv[:min(1, len(kv))]+name)] = kv
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	slices.Sort(names)
	var b []uint16
	for _, n := range names {
		u, err := windows.UTF16FromString(byName[n]) // with its NUL
		if err != nil {
			return nil, err
		}
		b = append(b, u...)
	}
	if len(b) == 0 {
		b = append(b, 0)
	}
	return append(b, 0), nil
}

// coord is a console size.
func coord(cols, rows uint16) windows.Coord {
	return windows.Coord{X: int16(min(cols, 0x7fff)), Y: int16(min(rows, 0x7fff))}
}

// Read reads the console's output.
func (p *conPTY) Read(b []byte) (int, error) { return p.out.Read(b) }

// Write writes to the console's input.
func (p *conPTY) Write(b []byte) (int, error) { return p.in.Write(b) }

// Resize sets the console's size.
func (p *conPTY) Resize(cols, rows uint16) error {
	return windows.ResizePseudoConsole(p.console, coord(cols, rows))
}

// Wait waits for the shell, for its exit code.
func (p *conPTY) Wait() (int, error) {
	if _, err := windows.WaitForSingleObject(p.process, windows.INFINITE); err != nil {
		return -1, err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(p.process, &code); err != nil {
		return -1, err
	}
	return int(code), nil
}

// HangUp closes the console, which sends what's attached to it
// CTRL_CLOSE_EVENT, as closing a console window does; its output ends once
// read.
func (p *conPTY) HangUp() { p.closeConsole() }

// Kill ends the shell and everything in its job.
func (p *conPTY) Kill() {
	if p.job != 0 {
		_ = windows.TerminateJobObject(p.job, 1)
	}
}

// Close closes the console (ending a Read in progress once its output is
// read), the pipes, and the job, which ends what the shell left running.
func (p *conPTY) Close() error {
	p.closeConsole()
	var err error
	p.closeOnce.Do(func() {
		_ = p.in.Close()
		err = p.out.Close()
		if p.process != 0 {
			windows.CloseHandle(p.process)
		}
		if p.job != 0 {
			windows.CloseHandle(p.job)
		}
	})
	return err
}

func (p *conPTY) closeConsole() {
	p.consoleOnce.Do(func() { windows.ClosePseudoConsole(p.console) })
}

// windowsShell is PowerShell 7 (pwsh) when it's installed, else Windows
// PowerShell, else cmd.
func windowsShell() string {
	if p, err := exec.LookPath("pwsh.exe"); err == nil {
		return p
	}
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	if p := filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe"); fileExists(p) {
		return p
	}
	if c := os.Getenv("ComSpec"); c != "" {
		return c
	}
	return filepath.Join(root, "System32", "cmd.exe")
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}
