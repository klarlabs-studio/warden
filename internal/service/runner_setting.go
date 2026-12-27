package service

import (
	"errors"
	"slices"

	"go.klarlabs.de/warden/internal/infrastructure/toolchain"
)

// runnerCommandKey is the setting in the clone's own git config that gives its
// gates a tree scope (ADR 0010) under the runner the program prints. It names a
// program to run, so it is never read from the repository's files.
const runnerCommandKey = "warden.runnerCommand"

func (s *Service) runnerCommand() (toolchain.RunnerCommand, bool) {
	program := s.repo.LocalConfigValue(runnerCommandKey)
	if program == "" {
		return toolchain.RunnerCommand{}, false
	}
	common, _ := s.repo.CommonDir() // without it Clone fails, and so the program is refused
	return toolchain.RunnerCommand{Program: program, Clone: s.cloneDirs, GitDir: common}, true
}

// cloneDirs are the git directory and the top levels of all worktrees. An error
// means that one of them is not known.
func (s *Service) cloneDirs() ([]string, error) {
	common, err := s.repo.CommonDir()
	if err != nil {
		return nil, err
	}
	tops, err := s.repo.WorktreeTops()
	if err != nil {
		return nil, err
	}
	main, bare, err := s.repo.ConfiguredWorktree(common)
	if err != nil {
		return nil, err
	}
	switch own, err := s.repo.GitDir(); {
	case err != nil:
		return nil, err
	case main != "":
		tops = append(tops, main)
	case !bare && own != common && slices.Contains(tops, common):
		// git lists the main worktree by the git directory when that is a
		// separate one, and nothing records the folder.
		return nil, errors.New("the folder of the main worktree is not known")
	}
	return append(tops, s.repo.Dir, common), nil
}

// RunnerSetting is the runner setting of this clone and its last answer. on is
// false when it is not set, asked when it never answered.
func (s *Service) RunnerSetting() (program string, last toolchain.RunnerAnswer, on, asked bool) {
	c, on := s.runnerCommand()
	if !on {
		return "", toolchain.RunnerAnswer{}, false, false
	}
	last, asked = c.Last()
	return c.Program, last, true, asked
}
