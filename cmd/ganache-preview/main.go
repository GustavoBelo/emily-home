// Command ganache-preview renders a clock frame without an attached device.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/HuskerMinion/techo5-dot/home/ganache"
)

func main() {
	input := flag.String("time", "", "local time in HH:MM (default now)")
	twelve := flag.Bool("12h", false, "use the 12-hour clock")
	check := flag.Bool("check", false, "print a diagnostic sequence for all display segments")
	flag.Parse()
	if *check {
		step := 0
		if err := ganache.CheckDisplay(func(f ganache.Frame) error {
			step++
			fmt.Printf("Frame %02d  %02x  colon=%t\n", step, f.Digits, f.Colon)
			render(f)
			return nil
		}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	at := time.Now()
	if *input != "" {
		var err error
		at, err = time.Parse("15:04", *input)
		if err != nil {
			fmt.Fprintln(os.Stderr, "expected a time in HH:MM")
			os.Exit(2)
		}
	}
	render(ganache.Clock(at, !*twelve))
}

func render(frame ganache.Frame) {
	for row, masks := range [3][3]byte{{0, 1, 0}, {32, 64, 2}, {16, 8, 4}} {
		for i, digit := range frame.Digits {
			if i == 2 && frame.Colon && row > 0 {
				fmt.Print("· ")
			} else if i == 2 {
				fmt.Print("  ")
			}
			for col, mask := range masks {
				if digit&mask != 0 {
					fmt.Printf("%c", "|_|"[col])
				} else {
					fmt.Print(" ")
				}
			}
			fmt.Print(" ")
		}
		fmt.Println()
	}
}
