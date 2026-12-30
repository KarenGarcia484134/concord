// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build (ppc64 || ppc64le) && vsx && !purego

#include "textflag.h"

// vpermxor, 16 a beat. flit = 1 line, lane = 8 regs. 64 regs, all taken
// omi is far -> dcbt +32

#ifdef GOARCH_ppc64le
#define HI R20
#define LO R0
#else
#define HI R0
#define LO R20
#endif

DATA last<>+0(SB)/8, $0
DATA last<>+8(SB)/8, $0
DATA last<>+16(SB)/8, $-1
DATA last<>+24(SB)/8, $-1
GLOBL last<>(SB), RODATA|NOPTR, $32

#define SOP \
	MOVD to+0(FP), R3; \
	MOVD at+8(FP), R8; \
	MOVD flits+16(FP), R9; \
	MOVD from+24(FP), R10; \
	MOVD k+32(FP), R11; \
	MOVD 0(R3), R4; \
	MOVD 8(R3), R5; \
	MOVD 16(R3), R6; \
	MOVD 24(R3), R7; \
	MOVD $16, R20; \
	MOVD $32, R21; \
	MOVD $48, R22; \
	MOVD $64, R23; \
	MOVD $80, R24; \
	MOVD $96, R25; \
	MOVD $112, R26

#define EOP \
	ADD $128, R4; \
	ADD $128, R5; \
	ADD $128, R6; \
	ADD $128, R7; \
	ADD $128, R8; \
	ADD $-1, R9; \
	CMP R9, $0

#define LOAD(r, a, b, c, d, e, f, g, h) \
	LXVD2X (r)(R0), a; \
	LXVD2X (r)(R20), b; \
	LXVD2X (r)(R21), c; \
	LXVD2X (r)(R22), d; \
	LXVD2X (r)(R23), e; \
	LXVD2X (r)(R24), f; \
	LXVD2X (r)(R25), g; \
	LXVD2X (r)(R26), h

#define STORE(r, a, b, c, d, e, f, g, h) \
	STXVD2X a, (r)(R0); \
	STXVD2X b, (r)(R20); \
	STXVD2X c, (r)(R21); \
	STXVD2X d, (r)(R22); \
	STXVD2X e, (r)(R23); \
	STXVD2X f, (r)(R24); \
	STXVD2X g, (r)(R25); \
	STXVD2X h, (r)(R26)

#define FLIT \
	MOVD (R14), R15; \
	MOVD 40(R14), R16; \
	ADD  R8, R15; \
	DCBT (R16)(R8); \
	LOAD(R15, VS32, VS33, VS34, VS35, VS36, VS37, VS38, VS39)

#define LANE(tab, a, b, c, d, e, f, g, h) \
	MOVD     tab(R14), R17; \
	LVX      (R17)(HI), V8; \
	LVX      (R17)(LO), V9; \
	VPERMXOR V8, V9, V0, V16; \
	VPERMXOR V8, V9, V1, V17; \
	VPERMXOR V8, V9, V2, V18; \
	VPERMXOR V8, V9, V3, V19; \
	VPERMXOR V8, V9, V4, V20; \
	VPERMXOR V8, V9, V5, V21; \
	VPERMXOR V8, V9, V6, V22; \
	VPERMXOR V8, V9, V7, V23; \
	XXLXOR   VS48, a, a; \
	XXLXOR   VS49, b, b; \
	XXLXOR   VS50, c, c; \
	XXLXOR   VS51, d, d; \
	XXLXOR   VS52, e, e; \
	XXLXOR   VS53, f, f; \
	XXLXOR   VS54, g, g; \
	XXLXOR   VS55, h, h

// p10, 2 flits a turn. 69 = xor3. dont cross 64
#define LXVPv(v, o, r) WORD $(0x18200000 + v*0x200000 + r*0x10000 + o)
#define LXVPs(s, o, r) WORD $(0x18000000 + s*0x200000 + r*0x10000 + o)
#define STXVPs(s, o, r) WORD $(0x18000001 + s*0x200000 + r*0x10000 + o)
#define XOR3(a, b, s) WORD $0x05000069; WORD $(0x88000016 + s*0x200040 + a*0x10000 + b*0x800)

#define LOAD2(r, s) \
	LXVPs((s+0), 0, r); \
	LXVPs((s+2), 32, r); \
	LXVPs((s+4), 64, r); \
	LXVPs((s+6), 96, r)

#define STORE2(r, s) \
	STXVPs((s+0), 0, r); \
	STXVPs((s+2), 32, r); \
	STXVPs((s+4), 64, r); \
	STXVPs((s+6), 96, r)

#define FLIT2 \
	MOVD (R14), R15; \
	MOVD 48(R14), R16; \
	MOVD 40(R14), R17; \
	MOVD 88(R14), R18; \
	ADD  R8, R15; \
	ADD  R8, R16; \
	DCBT (R17)(R8); \
	DCBT (R18)(R8); \
	LXVPv(0, 0, 15); \
	LXVPv(2, 32, 15); \
	LXVPv(4, 64, 15); \
	LXVPv(6, 96, 15); \
	LXVPv(8, 0, 16); \
	LXVPv(10, 32, 16); \
	LXVPv(12, 64, 16); \
	LXVPv(14, 96, 16)

#define HALF(a, b, c, d, e, f, g, h, s) \
	VPERMXOR V16, V17, a, V20; \
	VPERMXOR V18, V19, e, V21; \
	VPERMXOR V16, V17, b, V22; \
	VPERMXOR V18, V19, f, V23; \
	VPERMXOR V16, V17, c, V24; \
	VPERMXOR V18, V19, g, V25; \
	VPERMXOR V16, V17, d, V26; \
	VPERMXOR V18, V19, h, V27; \
	XOR3(20, 21, (s+0)); \
	XOR3(22, 23, (s+1)); \
	XOR3(24, 25, (s+2)); \
	XOR3(26, 27, (s+3))

#define LANE2(tab, s) \
	MOVD (8+tab*8)(R14), R17; \
	MOVD (56+tab*8)(R14), R18; \
	LXVPv(16, 0, 17); \
	LXVPv(18, 0, 18); \
	HALF(V0, V1, V2, V3, V8, V9, V10, V11, s); \
	HALF(V4, V5, V6, V7, V12, V13, V14, V15, (s+4))

TEXT ·mulAddVSX(SB), NOSPLIT, $0-32
	MOVD  tab+0(FP), R3
	MOVD  dst+8(FP), R4
	MOVD  src+16(FP), R5
	MOVD  n+24(FP), R6
	MOVD  $16, R20
	LVX   (R3)(HI), V8
	LVX   (R3)(LO), V9
	ANDCC $15, R6, R7
	BEQ   whole
	SUB      R7, R6
	ADD      R7, R6, R8
	SUB      R20, R8
	MOVD     $last<>(SB), R9
	LXVD2X   (R5)(R8), VS32
	LXVD2X   (R4)(R8), VS33
	LXVD2X   (R9)(R7), VS34
	VPERMXOR V8, V9, V0, V0
	XXLAND   VS32, VS34, VS32
	XXLXOR   VS32, VS33, VS33
	STXVD2X  VS33, (R4)(R8)

whole:
	SRD  $4, R6
	MOVD R6, CTR
	MOVD $0, R8

add:
	LXVD2X   (R5)(R8), VS32
	LXVD2X   (R4)(R8), VS33
	VPERMXOR V8, V9, V0, V0
	XXLXOR   VS32, VS33, VS33
	STXVD2X  VS33, (R4)(R8)
	ADD      $16, R8
	BDNZ     add
	RET

TEXT ·mulVSX(SB), NOSPLIT, $0-32
	MOVD tab+0(FP), R3
	MOVD dst+8(FP), R4
	MOVD src+16(FP), R5
	MOVD n+24(FP), R6
	MOVD $16, R20
	LVX  (R3)(HI), V8
	LVX  (R3)(LO), V9
	SRD  $4, R6
	MOVD R6, CTR
	MOVD $0, R8

mul:
	LXVD2X   (R5)(R8), VS32
	VPERMXOR V8, V9, V0, V0
	STXVD2X  VS32, (R4)(R8)
	ADD      $16, R8
	BDNZ     mul
	RET

TEXT ·sum1VSX(SB), NOSPLIT, $0-40
	SOP

flit:
	LOAD(R4, VS0, VS1, VS2, VS3, VS4, VS5, VS6, VS7)
	MOVD R10, R14
	MOVD R11, CTR
	PCALIGN $32

turn:
	FLIT
	LANE(8, VS0, VS1, VS2, VS3, VS4, VS5, VS6, VS7)
	ADD  $48, R14
	BDNZ turn
	STORE(R4, VS0, VS1, VS2, VS3, VS4, VS5, VS6, VS7)
	EOP
	BNE  flit
	RET

TEXT ·sum2VSX(SB), NOSPLIT, $0-40
	SOP

flit:
	LOAD(R4, VS0, VS1, VS2, VS3, VS4, VS5, VS6, VS7)
	LOAD(R5, VS8, VS9, VS10, VS11, VS12, VS13, VS14, VS15)
	MOVD R10, R14
	MOVD R11, CTR
	PCALIGN $32

turn:
	FLIT
	LANE(8, VS0, VS1, VS2, VS3, VS4, VS5, VS6, VS7)
	LANE(16, VS8, VS9, VS10, VS11, VS12, VS13, VS14, VS15)
	ADD  $48, R14
	BDNZ turn
	STORE(R4, VS0, VS1, VS2, VS3, VS4, VS5, VS6, VS7)
	STORE(R5, VS8, VS9, VS10, VS11, VS12, VS13, VS14, VS15)
	EOP
	BNE  flit
	RET

TEXT ·sum4VSX(SB), NOSPLIT, $0-40
	SOP

flit:
	LOAD(R4, VS0, VS1, VS2, VS3, VS4, VS5, VS6, VS7)
	LOAD(R5, VS8, VS9, VS10, VS11, VS12, VS13, VS14, VS15)
	LOAD(R6, VS16, VS17, VS18, VS19, VS20, VS21, VS22, VS23)
	LOAD(R7, VS24, VS25, VS26, VS27, VS28, VS29, VS30, VS31)
	MOVD R10, R14
	MOVD R11, CTR
	PCALIGN $32

turn:
	FLIT
	LANE(8, VS0, VS1, VS2, VS3, VS4, VS5, VS6, VS7)
	LANE(16, VS8, VS9, VS10, VS11, VS12, VS13, VS14, VS15)
	LANE(24, VS16, VS17, VS18, VS19, VS20, VS21, VS22, VS23)
	LANE(32, VS24, VS25, VS26, VS27, VS28, VS29, VS30, VS31)
	ADD  $48, R14
	BDNZ turn
	STORE(R4, VS0, VS1, VS2, VS3, VS4, VS5, VS6, VS7)
	STORE(R5, VS8, VS9, VS10, VS11, VS12, VS13, VS14, VS15)
	STORE(R6, VS16, VS17, VS18, VS19, VS20, VS21, VS22, VS23)
	STORE(R7, VS24, VS25, VS26, VS27, VS28, VS29, VS30, VS31)
	EOP
	BNE  flit
	RET

TEXT ·sum1P10(SB), NOSPLIT, $0-40
	SOP
	SRD $1, R11

flit:
	LOAD2(4, 0)
	MOVD R10, R14
	MOVD R11, CTR
	PCALIGN $32

turn:
	FLIT2
	LANE2(0, 0)
	ADD  $96, R14
	BDNZ turn
	STORE2(4, 0)
	EOP
	BNE  flit
	RET

TEXT ·sum2P10(SB), NOSPLIT, $0-40
	SOP
	SRD $1, R11

flit:
	LOAD2(4, 0)
	LOAD2(5, 8)
	MOVD R10, R14
	MOVD R11, CTR
	PCALIGN $32

turn:
	FLIT2
	LANE2(0, 0)
	LANE2(1, 8)
	ADD  $96, R14
	BDNZ turn
	STORE2(4, 0)
	STORE2(5, 8)
	EOP
	BNE  flit
	RET

TEXT ·sum4P10(SB), NOSPLIT, $0-40
	SOP
	SRD $1, R11

flit:
	LOAD2(4, 0)
	LOAD2(5, 8)
	LOAD2(6, 16)
	LOAD2(7, 24)
	MOVD R10, R14
	MOVD R11, CTR
	PCALIGN $32

turn:
	FLIT2
	LANE2(0, 0)
	LANE2(1, 8)
	LANE2(2, 16)
	LANE2(3, 24)
	ADD  $96, R14
	BDNZ turn
	STORE2(4, 0)
	STORE2(5, 8)
	STORE2(6, 16)
	STORE2(7, 24)
	EOP
	BNE  flit
	RET
