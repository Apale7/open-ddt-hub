//go:build windows && amd64

#include "textflag.h"

// Pure static-assembly Windows x64 Vectored Continue Handler (VCH) + RtlCaptureContext /
// RtlRestoreContext guard for IGraphicsCaptureItemInterop::CreateForWindow / CreateForMonitor.
//
// Why this exists:
//   Early Windows 10 builds (1903/1909/2004, e.g. Build 19041) contain a bug in GraphicsCapture.dll
//   where IGraphicsCaptureItemInterop::CreateForWindow throws an uncaught C++ winrt::hresult_error
//   (0xE06D7363) across the COM ABI boundary instead of converting it to E_INVALIDARG (0x80070057).
//   In pure Go (CGO_ENABLED=0), uncaught native exceptions reach runtime.lastcontinuehandler and
//   hard-crash the process via winthrow (exit code 2).
//
// Why this is safe:
//   - Registered via AddVectoredContinueHandler(1, ...), which runs ONLY if no SEH/C++ handler
//     caught the exception (zero interference with normal C++ try/catch on Windows 11 / patched Win10)
//     and runs BEFORE Go's lastcontinuehandler.
//   - Strictly scoped to ExceptionCode == 0xE06D7363 AND the exact OS thread currently inside
//     wgcGuardedCall4ABI0 (matched via TEB.ClientId.UniqueThread at GS:0x48).
//   - Never invokes Go code / cgocallback from inside the VCH; uses standard OS APIs
//     kernel32!RtlCaptureContext + ntdll!RtlRestoreContext with zero VirtualAlloc / RWX memory.
//
// Layout of wgcGuardState (16-byte aligned; verified by unit test):
//     0(R):  savedCtx      [1232]byte (Windows x64 CONTEXT, 16-byte aligned)
//  1232(R):  activeTID     uint64     (currently guarded OS thread ID, 0 when disarmed)
//  1240(R):  rtlCaptureCtx uint64     (kernel32!RtlCaptureContext address)
//  1248(R):  rtlRestoreCtx uint64     (ntdll!RtlRestoreContext address)
//  1256(R):  caughtCode    uint64     (0xE06D7363 when recovered, else 0)
//  1264(R):  caughtParam0  uint64     (ExceptionInformation[0])
//  1272(R):  caughtParam1  uint64     (ExceptionInformation[1])
//  1280(R):  vchHits       uint64     (diagnostic counter of VCH recoveries)
//  1288(R):  callFn        uint64     (saved target function pointer across RtlCaptureContext)
//  1296(R):  callArg0      uint64
//  1304(R):  callArg1      uint64
//  1312(R):  callArg2      uint64
//  1320(R):  callArg3      uint64

// wgcGuardedCall4ABI0 is invoked via syscall.SyscallN using the Windows x64 calling convention:
//   CX     = fn (target 4-arg COM function pointer)
//   DX     = arg0 (COM this)
//   R8     = arg1
//   R9     = arg2
//   40(SP) = arg3
//   48(SP) = state (*wgcGuardState, 16-byte aligned)
TEXT ·wgcGuardedCall4ABI0(SB),NOSPLIT|NOFRAME,$0
	MOVQ	48(SP), R11		// R11 = state
	MOVQ	40(SP), R10		// R10 = arg3

	// Stash call target & args in state (caller holds wgcGuardMu)
	MOVQ	CX,  1288(R11)
	MOVQ	DX,  1296(R11)
	MOVQ	R8,  1304(R11)
	MOVQ	R9,  1312(R11)
	MOVQ	R10, 1320(R11)
	MOVQ	$0,  1256(R11)		// caughtCode = 0
	MOVQ	$0,  1264(R11)		// caughtParam0 = 0
	MOVQ	$0,  1272(R11)		// caughtParam1 = 0

	// On entry SP%16 == 8 (return address pushed by runtime.asmstdcall).
	// SUBQ $40 gives SP%16 == 0 plus 32 bytes of Windows x64 shadow space.
	SUBQ	$40, SP

	// Capture full x64 CONTEXT into state.savedCtx (offset 0, 16-byte aligned)
	MOVQ	R11, CX
	MOVQ	1240(R11), AX		// kernel32!RtlCaptureContext
	CALL	AX

	// Both initial execution and RtlRestoreContext recovery land right here.
	MOVQ	·gWGCGuardStatePtr(SB), R11
	MOVQ	1256(R11), AX		// caughtCode
	TESTQ	AX, AX
	JNZ	recovered

	// Arm guard for THIS OS thread: activeTID = TEB.ClientId.UniqueThread (GS:0x48)
	MOVL	0x48(GS), AX
	MOVQ	AX, 1232(R11)

	// Invoke target COM method: fn(arg0, arg1, arg2, arg3)
	MOVQ	1288(R11), AX
	MOVQ	1296(R11), CX
	MOVQ	1304(R11), DX
	MOVQ	1312(R11), R8
	MOVQ	1320(R11), R9
	CALL	AX

	// Normal return: disarm guard immediately
	MOVQ	·gWGCGuardStatePtr(SB), R11
	MOVQ	$0, 1232(R11)
	ADDQ	$40, SP
	RET

recovered:
	// Disarm guard and return E_INVALIDARG (0x80070057, zero-extended) to Go
	MOVQ	$0, 1232(R11)
	MOVL	$0x80070057, AX
	ADDQ	$40, SP
	RET

// wgcGuardVCHABI0 is a raw Windows x64 Vectored Continue Handler (First=1).
// Runs purely on the OS stack without touching Go runtime/TLS/cgocallback.
// Entry: CX = PEXCEPTION_POINTERS (0(CX) = PEXCEPTION_RECORD, 8(CX) = PCONTEXT)
TEXT ·wgcGuardVCHABI0(SB),NOSPLIT|NOFRAME,$0
	MOVQ	·gWGCGuardStatePtr(SB), R11
	TESTQ	R11, R11
	JZ	continue_search

	// Fast path: match guarded OS thread ID
	MOVQ	1232(R11), R10		// activeTID
	TESTQ	R10, R10
	JZ	continue_search
	MOVL	0x48(GS), R9		// current OS TID (zero-extended)
	CMPQ	R9, R10
	JNE	continue_search

	// Match ONLY MSVC C++ exception (0xE06D7363); leave all other faults untouched
	TESTQ	CX, CX
	JZ	continue_search
	MOVQ	0(CX), R8		// PEXCEPTION_RECORD
	TESTQ	R8, R8
	JZ	continue_search
	MOVL	0(R8), AX		// ExceptionCode
	CMPL	AX, $0xE06D7363
	JNE	continue_search

	// Verify ntdll!RtlRestoreContext is available
	MOVQ	1248(R11), R10
	TESTQ	R10, R10
	JZ	continue_search

	// Disarm guard BEFORE restoring context to prevent re-entrancy
	MOVQ	$0, 1232(R11)
	INCQ	1280(R11)		// vchHits++
	MOVL	$0xE06D7363, AX		// zero-extend 0xE06D7363 -> 64-bit caughtCode
	MOVQ	AX, 1256(R11)		// caughtCode -> triggers `recovered:` branch
	MOVL	24(R8), AX		// NumberParameters
	CMPL	AX, $1
	JB	do_restore
	MOVQ	32(R8), DX		// ExceptionInformation[0]
	MOVQ	DX, 1264(R11)
	CMPL	AX, $2
	JB	do_restore
	MOVQ	40(R8), DX		// ExceptionInformation[1]
	MOVQ	DX, 1272(R11)

do_restore:
	// Call ntdll!RtlRestoreContext(&state.savedCtx, NULL) — never returns.
	SUBQ	$40, SP
	MOVQ	R11, CX			// 1st arg: &state.savedCtx
	XORQ	DX, DX			// 2nd arg: ExceptionRecord = NULL
	CALL	R10

continue_search:
	XORL	AX, AX			// EXCEPTION_CONTINUE_SEARCH (0)
	RET

TEXT ·wgcGuardedCall4PC(SB),NOSPLIT,$0-8
	LEAQ	·wgcGuardedCall4ABI0(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

TEXT ·wgcGuardVCHPC(SB),NOSPLIT,$0-8
	LEAQ	·wgcGuardVCHABI0(SB), AX
	MOVQ	AX, ret+0(FP)
	RET
