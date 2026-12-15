package ganache

import "fmt"

// CheckDisplay walks each logical segment separately to expose swapped digits
// and crossed segments. The adapter controls pacing and physical mapping.
func CheckDisplay(show func(Frame) error) (err error) {
	defer func() {
		if clear := show(Frame{}); clear != nil && err == nil {
			err = fmt.Errorf("clear display: %w", clear)
		}
	}()
	for digit := range 4 {
		for segment := range 7 {
			var frame Frame
			frame.Digits[digit] = 1 << segment
			if err := show(frame); err != nil {
				return fmt.Errorf("digit %d segment %c: %w", digit+1, 'a'+segment, err)
			}
		}
	}
	if err := show(Frame{Colon: true}); err != nil {
		return fmt.Errorf("separator: %w", err)
	}
	return show(Frame{Digits: [4]byte{127, 127, 127, 127}, Colon: true})
}
