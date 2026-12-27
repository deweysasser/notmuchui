package program

import "fmt"

// Version is created by the Makefile and passed in as a linker flag.  When go 1.18 is released, this will be replaced
// with the built-in mechanism

var Version = "unknown"

// VersionCmd prints the program version
type VersionCmd struct{}

func (v *VersionCmd) Run(program *Options) error {
	_ = program
	_, _ = fmt.Println(Version)
	return nil
}

// VersionFlag is --version. It answers before kong checks that a command was given, which happens before AfterApply
type VersionFlag bool

// BeforeReset prints the version and exits
func (v VersionFlag) BeforeReset() error {
	fmt.Println(Version)
	exitFunc(0)
	return nil
}
