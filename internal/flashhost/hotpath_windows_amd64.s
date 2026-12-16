//go:build windows && amd64

#include "textflag.h"

// Offsets into hotpathAsmState (all 8-byte aligned scalars; verified in TestHotpathAsmLayout):
//    0: seq                uint64
//    8: adjusted           uint64
//   16: perfOn             uint64
//   24: origQPC            uintptr
//   32: origTGT            uintptr
//   40: origGTC            uintptr
//   48: origGTC64          uintptr
//   56: goCbQPC            uintptr
//   64: goCbTGT            uintptr
//   72: goCbGTC            uintptr
//   80: goCbGTC64          uintptr
//   88: baseQPC            int64
//   96: virtQPCInt         int64
//  104: virtQPC            float64
//  112: rate               float64
//  120: rateIsOne          uint64
//  128: virtTGT            float64
//  136: virtGTC            float64
//  144: virtGTC64          float64
//  152: msPerQPCScaled     float64
//  160: fastChildHWND      uintptr
//  168: fastChildOrig      uintptr
//  176: callWindowProcAddr uintptr
//  184: goCbChildWndProc   uintptr
//  192: addrQPC            uintptr
//  200: addrTGT            uintptr
//  208: addrGTC            uintptr
//  216: addrGTC64          uintptr

// BOOL QueryPerformanceCounter(LARGE_INTEGER *lpPerformanceCount)
TEXT ·speedQPCThunkABI0(SB),NOSPLIT|NOFRAME,$0
	MOVQ	·gHotpathStatePtr(SB), R11
	TESTQ	R11, R11
	JZ	qpc_go_fallback

	// If perf telemetry is active, delegate to Go callback for exact atomic counters.
	CMPQ	16(R11), $0
	JNE	qpc_go_fallback

	TESTQ	CX, CX
	JZ	qpc_null_ptr

	// Resolve native QueryPerformanceCounter pointer (origQPC, else addrQPC).
	MOVQ	24(R11), AX
	TESTQ	AX, AX
	JNZ	qpc_have_fn
	MOVQ	192(R11), AX
	TESTQ	AX, AX
	JZ	qpc_go_fallback

qpc_have_fn:
	// Fast 1.0x pass-through: tail-jump directly into KERNEL32!QueryPerformanceCounter.
	CMPQ	8(R11), $0
	JNE	qpc_virtual
	JMP	AX

qpc_null_ptr:
	XORL	AX, AX
	RET

qpc_virtual:
	// On entry SP%16 == 8. SUBQ $56 aligns SP%16 == 0 + 32B shadow + localRaw(32) + saved lpCount(40).
	SUBQ	$56, SP
	MOVQ	CX, 40(SP)
	LEAQ	32(SP), CX
	CALL	AX
	TESTL	AX, AX
	JZ	qpc_virt_fail

	MOVQ	·gHotpathStatePtr(SB), R11
	MOVQ	32(SP), R9		// localRaw

qpc_seq_retry:
	MOVQ	0(R11), R10		// seq1
	TESTQ	$1, R10
	JNZ	qpc_seq_retry

	MOVQ	88(R11), R8		// baseQPC
	MOVQ	120(R11), DX		// rateIsOne
	MOVQ	96(R11), AX		// virtQPCInt
	MOVSD	104(R11), X0		// virtQPC
	MOVSD	112(R11), X1		// rate

	MOVQ	0(R11), CX		// seq2 (lpCount is safely saved at 40(SP))
	CMPQ	CX, R10
	JNE	qpc_seq_retry
	SUBQ	R8, R9			// dq = localRaw - baseQPC
	TESTQ	R9, R9
	JGE	qpc_dq_nonneg
	XORQ	R9, R9

qpc_dq_nonneg:
	TESTQ	DX, DX
	JZ	qpc_scaled
	ADDQ	R9, AX			// virtQPCInt + dq
	JMP	qpc_store

qpc_scaled:
	CVTSQ2SD	R9, X2
	MULSD	X1, X2
	ADDSD	X0, X2
	CVTTSD2SQ	X2, AX

qpc_store:
	MOVQ	40(SP), CX
	MOVQ	AX, 0(CX)
	MOVL	$1, AX
	ADDQ	$56, SP
	RET

qpc_virt_fail:
	XORL	AX, AX
	ADDQ	$56, SP
	RET

qpc_go_fallback:
	TESTQ	R11, R11
	JZ	qpc_ret_zero
	MOVQ	56(R11), AX
	TESTQ	AX, AX
	JZ	qpc_ret_zero
	JMP	AX
qpc_ret_zero:
	XORL	AX, AX
	RET

// DWORD timeGetTime(void)
TEXT ·speedTGTThunkABI0(SB),NOSPLIT|NOFRAME,$0
	MOVQ	·gHotpathStatePtr(SB), R11
	TESTQ	R11, R11
	JZ	tgt_go_fallback
	CMPQ	16(R11), $0
	JNE	tgt_go_fallback

	CMPQ	8(R11), $0
	JNE	tgt_virtual
	MOVQ	32(R11), AX		// origTGT
	TESTQ	AX, AX
	JNZ	tgt_tail
	MOVQ	200(R11), AX		// addrTGT
	TESTQ	AX, AX
	JZ	tgt_go_fallback
tgt_tail:
	JMP	AX

tgt_virtual:
	MOVQ	24(R11), AX		// origQPC
	TESTQ	AX, AX
	JNZ	tgt_have_qpc
	MOVQ	192(R11), AX		// addrQPC
	TESTQ	AX, AX
	JZ	tgt_go_fallback
tgt_have_qpc:
	SUBQ	$40, SP
	LEAQ	32(SP), CX
	CALL	AX
	MOVQ	·gHotpathStatePtr(SB), R11
	TESTL	AX, AX
	JZ	tgt_qpc_fail
	MOVQ	32(SP), R9		// localRaw
tgt_seq_retry:
	MOVQ	0(R11), R10
	TESTQ	$1, R10
	JNZ	tgt_seq_retry
	MOVQ	88(R11), R8		// baseQPC
	MOVSD	128(R11), X0		// virtTGT
	MOVSD	152(R11), X1		// msPerQPCScaled
	MOVQ	0(R11), AX
	CMPQ	AX, R10
	JNE	tgt_seq_retry
	SUBQ	R8, R9
	TESTQ	R9, R9
	JGE	tgt_dq_ok
	XORQ	R9, R9
tgt_dq_ok:
	CVTSQ2SD	R9, X2
	MULSD	X1, X2
	ADDSD	X0, X2
	CVTTSD2SQ	X2, AX
	MOVL	AX, AX			// uint32 truncate + zero-extend
	ADDQ	$40, SP
	RET

tgt_qpc_fail:
	MOVQ	0(R11), R10
	TESTQ	$1, R10
	JNZ	tgt_qpc_fail
	MOVSD	128(R11), X0
	MOVQ	0(R11), AX
	CMPQ	AX, R10
	JNE	tgt_qpc_fail
	CVTTSD2SQ	X0, AX
	MOVL	AX, AX
	ADDQ	$40, SP
	RET

tgt_go_fallback:
	TESTQ	R11, R11
	JZ	tgt_ret_zero
	MOVQ	64(R11), AX
	TESTQ	AX, AX
	JZ	tgt_ret_zero
	JMP	AX
tgt_ret_zero:
	XORL	AX, AX
	RET

// DWORD GetTickCount(void)
TEXT ·speedGTCThunkABI0(SB),NOSPLIT|NOFRAME,$0
	MOVQ	·gHotpathStatePtr(SB), R11
	TESTQ	R11, R11
	JZ	gtc_go_fallback
	CMPQ	16(R11), $0
	JNE	gtc_go_fallback

	CMPQ	8(R11), $0
	JNE	gtc_virtual
	MOVQ	40(R11), AX		// origGTC
	TESTQ	AX, AX
	JNZ	gtc_tail
	MOVQ	208(R11), AX		// addrGTC
	TESTQ	AX, AX
	JZ	gtc_go_fallback
gtc_tail:
	JMP	AX

gtc_virtual:
	MOVQ	24(R11), AX
	TESTQ	AX, AX
	JNZ	gtc_have_qpc
	MOVQ	192(R11), AX
	TESTQ	AX, AX
	JZ	gtc_go_fallback
gtc_have_qpc:
	SUBQ	$40, SP
	LEAQ	32(SP), CX
	CALL	AX
	MOVQ	·gHotpathStatePtr(SB), R11
	TESTL	AX, AX
	JZ	gtc_qpc_fail
	MOVQ	32(SP), R9
gtc_seq_retry:
	MOVQ	0(R11), R10
	TESTQ	$1, R10
	JNZ	gtc_seq_retry
	MOVQ	88(R11), R8
	MOVSD	136(R11), X0		// virtGTC
	MOVSD	152(R11), X1		// msPerQPCScaled
	MOVQ	0(R11), AX
	CMPQ	AX, R10
	JNE	gtc_seq_retry
	SUBQ	R8, R9
	TESTQ	R9, R9
	JGE	gtc_dq_ok
	XORQ	R9, R9
gtc_dq_ok:
	CVTSQ2SD	R9, X2
	MULSD	X1, X2
	ADDSD	X0, X2
	CVTTSD2SQ	X2, AX
	MOVL	AX, AX
	ADDQ	$40, SP
	RET

gtc_qpc_fail:
	MOVQ	0(R11), R10
	TESTQ	$1, R10
	JNZ	gtc_qpc_fail
	MOVSD	136(R11), X0
	MOVQ	0(R11), AX
	CMPQ	AX, R10
	JNE	gtc_qpc_fail
	CVTTSD2SQ	X0, AX
	MOVL	AX, AX
	ADDQ	$40, SP
	RET

gtc_go_fallback:
	TESTQ	R11, R11
	JZ	gtc_ret_zero
	MOVQ	72(R11), AX
	TESTQ	AX, AX
	JZ	gtc_ret_zero
	JMP	AX
gtc_ret_zero:
	XORL	AX, AX
	RET

// ULONGLONG GetTickCount64(void)
TEXT ·speedGTC64ThunkABI0(SB),NOSPLIT|NOFRAME,$0
	MOVQ	·gHotpathStatePtr(SB), R11
	TESTQ	R11, R11
	JZ	gtc64_go_fallback
	CMPQ	16(R11), $0
	JNE	gtc64_go_fallback

	CMPQ	8(R11), $0
	JNE	gtc64_virtual
	MOVQ	48(R11), AX		// origGTC64
	TESTQ	AX, AX
	JNZ	gtc64_tail
	MOVQ	216(R11), AX		// addrGTC64
	TESTQ	AX, AX
	JZ	gtc64_go_fallback
gtc64_tail:
	JMP	AX

gtc64_virtual:
	MOVQ	24(R11), AX
	TESTQ	AX, AX
	JNZ	gtc64_have_qpc
	MOVQ	192(R11), AX
	TESTQ	AX, AX
	JZ	gtc64_go_fallback
gtc64_have_qpc:
	SUBQ	$40, SP
	LEAQ	32(SP), CX
	CALL	AX
	MOVQ	·gHotpathStatePtr(SB), R11
	TESTL	AX, AX
	JZ	gtc64_qpc_fail
	MOVQ	32(SP), R9
gtc64_seq_retry:
	MOVQ	0(R11), R10
	TESTQ	$1, R10
	JNZ	gtc64_seq_retry
	MOVQ	88(R11), R8
	MOVSD	144(R11), X0		// virtGTC64
	MOVSD	152(R11), X1		// msPerQPCScaled
	MOVQ	0(R11), AX
	CMPQ	AX, R10
	JNE	gtc64_seq_retry
	SUBQ	R8, R9
	TESTQ	R9, R9
	JGE	gtc64_dq_ok
	XORQ	R9, R9
gtc64_dq_ok:
	CVTSQ2SD	R9, X2
	MULSD	X1, X2
	ADDSD	X0, X2
	CVTTSD2SQ	X2, AX
	ADDQ	$40, SP
	RET

gtc64_qpc_fail:
	MOVQ	0(R11), R10
	TESTQ	$1, R10
	JNZ	gtc64_qpc_fail
	MOVSD	144(R11), X0
	MOVQ	0(R11), AX
	CMPQ	AX, R10
	JNE	gtc64_qpc_fail
	CVTTSD2SQ	X0, AX
	ADDQ	$40, SP
	RET

gtc64_go_fallback:
	TESTQ	R11, R11
	JZ	gtc64_ret_zero
	MOVQ	80(R11), AX
	TESTQ	AX, AX
	JZ	gtc64_ret_zero
	JMP	AX
gtc64_ret_zero:
	XORL	AX, AX
	RET

// LRESULT CALLBACK flashChildWndProc(HWND hwnd, UINT msg, WPARAM wParam, LPARAM lParam)
TEXT ·flashChildWndProcThunkABI0(SB),NOSPLIT|NOFRAME,$0
	// Suppress Flash native right-click context menu directly on OS stack.
	CMPL	DX, $0x0204		// WM_RBUTTONDOWN
	JEQ	child_suppress
	CMPL	DX, $0x0205		// WM_RBUTTONUP
	JEQ	child_suppress
	CMPL	DX, $0x0206		// WM_RBUTTONDBLCLK
	JEQ	child_suppress
	CMPL	DX, $0x007B		// WM_CONTEXTMENU
	JEQ	child_suppress

	MOVQ	·gHotpathStatePtr(SB), R11
	TESTQ	R11, R11
	JZ	child_ret_zero

	CMPL	DX, $0x0082		// WM_NCDESTROY -> Go map cleanup
	JEQ	child_go_fallback

	MOVQ	160(R11), R10		// fastChildHWND
	CMPQ	CX, R10
	JNE	child_go_fallback
	MOVQ	168(R11), R10		// fastChildOrig
	TESTQ	R10, R10
	JZ	child_go_fallback
	MOVQ	176(R11), AX		// callWindowProcAddr
	TESTQ	AX, AX
	JZ	child_go_fallback

	// Observe only WM_SETFOCUS / WM_KILLFOCUS. Return from Go before
	// entering Flash, preserving the original native forwarding path.
	LEAL	-7(DX), R11
	CMPL	R11, $1
	JA	child_forward
	SUBQ	$88, SP
	MOVQ	CX, 32(SP)
	MOVQ	DX, 40(SP)
	MOVQ	R8, 48(SP)
	MOVQ	R9, 56(SP)
	MOVQ	R10, 64(SP)
	MOVQ	AX, 72(SP)
	MOVQ	·cbTraceFlashFocus(SB), AX
	CALL	AX
	MOVQ	32(SP), CX
	MOVQ	40(SP), DX
	MOVQ	48(SP), R8
	MOVQ	56(SP), R9
	MOVQ	64(SP), R10
	MOVQ	72(SP), AX
	ADDQ	$88, SP

child_forward:
	// CallWindowProcW(orig, hwnd, msg, wParam, lParam)
	SUBQ	$56, SP
	MOVQ	R9, 32(SP)		// arg5: lParam
	MOVQ	R8, R9			// arg4: wParam
	MOVQ	DX, R8			// arg3: msg
	MOVQ	CX, DX			// arg2: hwnd
	MOVQ	R10, CX			// arg1: orig
	CALL	AX
	ADDQ	$56, SP
	RET

child_suppress:
	XORL	AX, AX
	RET

child_go_fallback:
	MOVQ	184(R11), AX
	TESTQ	AX, AX
	JZ	child_ret_zero
	JMP	AX
child_ret_zero:
	XORL	AX, AX
	RET

// UpdateWindow can synchronously re-enter Flash. If Flash jumps back to its
// recovery point, it must not skip a live Go callback. Return from the policy
// callback first, then tail-call USER32 on the caller's original Windows stack.
TEXT ·paintUpdateWindowThunkABI0(SB),NOSPLIT|NOFRAME,$0
	SUBQ	$40, SP // 32-byte Win64 shadow space + saved HWND
	MOVQ	CX, 32(SP)
	MOVQ	·cbSuppressPaintUpdateWindow(SB), AX
	CALL	AX
	MOVQ	32(SP), CX
	ADDQ	$40, SP
	TESTQ	AX, AX
	JNZ	update_return
	MOVQ	·origPaintUpdateWindow(SB), AX
	TESTQ	AX, AX
	JZ	update_return
	JMP	AX
update_return:
	RET

TEXT ·paintUpdateWindowThunkPC(SB),NOSPLIT,$0-8
	LEAQ	·paintUpdateWindowThunkABI0(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

TEXT ·speedQPCThunkPC(SB),NOSPLIT,$0-8
	LEAQ	·speedQPCThunkABI0(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

TEXT ·speedTGTThunkPC(SB),NOSPLIT,$0-8
	LEAQ	·speedTGTThunkABI0(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

TEXT ·speedGTCThunkPC(SB),NOSPLIT,$0-8
	LEAQ	·speedGTCThunkABI0(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

TEXT ·speedGTC64ThunkPC(SB),NOSPLIT,$0-8
	LEAQ	·speedGTC64ThunkABI0(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

TEXT ·flashChildWndProcThunkPC(SB),NOSPLIT,$0-8
	LEAQ	·flashChildWndProcThunkABI0(SB), AX
	MOVQ	AX, ret+0(FP)
	RET
