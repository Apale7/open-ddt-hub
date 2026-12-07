//go:build windows

package flashhost

const timerIDInputHold = 3

type inputFilterEngine struct{}

func newInputFilterEngine() *inputFilterEngine { return nil }
func (h *Host) tickInputHoldTimerOnUI()        {}
func (h *Host) filterMessageOnUI(_ *msgStruct) bool { return false }
