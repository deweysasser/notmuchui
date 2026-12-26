package main

import (
	"os"

	"github.com/deweysasser/notmuchui/program"
)

func main() { os.Exit(program.Main(os.Args[1:])) }
