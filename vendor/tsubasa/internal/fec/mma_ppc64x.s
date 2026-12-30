// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build (ppc64 || ppc64le) && vsx && !purego

#include "textflag.h"

// no xor in here, only sums. 2 bits/byte 7 apart, low one is the xor
// 15 ok, 16 overflows. x^n = bit 7n mod 32

DATA fold<>+0(SB)/8, $48
DATA fold<>+8(SB)/8, $32
DATA fold<>+16(SB)/8, $16
DATA fold<>+24(SB)/8, $0
DATA fold<>+32(SB)/8, $0x0000408100004081
DATA fold<>+40(SB)/8, $0x0000408100004081
DATA fold<>+48(SB)/8, $0x0000080800000808
DATA fold<>+56(SB)/8, $0x02020A0A02020A0A
DATA fold<>+64(SB)/8, $0x0001808100018081
DATA fold<>+72(SB)/8, $0x2021A0A12021A0A1
DATA fold<>+80(SB)/8, $0x0010001004140414
DATA fold<>+88(SB)/8, $0x0010001004140414
DATA fold<>+96(SB)/8, $0x001D001D405D405D
DATA fold<>+104(SB)/8, $0x001D001D405D405D
GLOBL fold<>(SB), RODATA|NOPTR, $112

#define SPLAT(i, v) WORD $(0xF00002D1 + v*0x200000 + i*0x800)
#define GER(a, b, acc) WORD $(0xEC00001E + acc*0x800000 + a*0x10000 + b*0x800)
#define GERPP(a, b, acc) WORD $(0xEC000016 + acc*0x800000 + a*0x10000 + b*0x800)
#define MFACC(acc) WORD $(0x7C000162 + acc*0x800000)
#define PACKW(a, b, t) WORD $(0x1000004E + t*0x200000 + a*0x10000 + b*0x800)
#define PACKH(a, b, t) WORD $(0x1000000E + t*0x200000 + a*0x10000 + b*0x800)
#define PARITY(s, r) WORD $0x0500001E; WORD $(0x8800055D + r*0x210000 + s*0x800)

#define ROWS(s, R, Q) \
	VRLW R, V19, R; \
	VRLW Q, V19, Q; \
	PARITY((s+12), s); \
	PARITY((s+28), (s+4)); \
	VRLW R, V20, R; \
	VRLW Q, V20, Q; \
	PARITY((s+8), s); \
	PARITY((s+24), (s+4)); \
	VRLW R, V20, R; \
	VRLW Q, V20, Q; \
	PARITY((s+4), s); \
	PARITY((s+20), (s+4)); \
	VRLW R, V20, R; \
	VRLW Q, V20, Q; \
	PARITY((s+0), s); \
	PARITY((s+16), (s+4))

#define HALVES(s, R, Q) \
	VSRW R, V28, V14; \
	VSRW Q, V28, V15; \
	VXOR R, V14, R; \
	VXOR Q, V15, Q; \
	PACKW(s, (s+4), s)

#define BYTES(s, R, Q, p, q) \
	PACKH(s, (s+1), 14); \
	VSRH     R, V29, R; \
	VSRH     Q, V29, Q; \
	PACKH(s, (s+1), 15); \
	VPERMXOR V24, V25, V14, V14; \
	VPERMXOR V26, V27, V15, V15; \
	LXSDX    (p)(R24), VS62; \
	LXSDX    (q)(R24), VS63; \
	XXPERMDI VS62, VS63, $0, VS62; \
	VXOR     V14, V30, V30; \
	VXOR     V15, V30, V30; \
	XXPERMDI VS62, VS62, $2, VS63; \
	STXSDX   VS62, (p)(R24); \
	STXSDX   VS63, (q)(R24)

TEXT ·sum4MMA(SB), NOSPLIT, $0-40
	MOVD   to+0(FP), R3
	MOVD   at+8(FP), R8
	MOVD   beats+16(FP), R9
	MOVD   from+24(FP), R10
	MOVD   k+32(FP), R11
	MOVD   0(R3), R4
	MOVD   8(R3), R5
	MOVD   16(R3), R6
	MOVD   24(R3), R7
	MOVD   $fold<>(SB), R12
	LXVD2X (R12)(R0), VS48
	ADD    $16, R12
	LXVD2X (R12)(R0), VS49
	ADD    $16, R12
	LXVD2X (R12)(R0), VS53
	ADD    $16, R12
	LXVD2X (R12)(R0), VS56
	ADD    $16, R12
	LXVD2X (R12)(R0), VS57
	ADD    $16, R12
	LXVD2X (R12)(R0), VS58
	ADD    $16, R12
	LXVD2X (R12)(R0), VS59
	SPLAT(0x81, 18)
	SPLAT(22, 19)
	SPLAT(14, 20)
	SPLAT(32, 22)
	SPLAT(64, 23)
	SPLAT(16, 28)
	SPLAT(8, 29)
	MOVD   $8, R20
	MOVD   $24, R21
	MOVD   $40, R22
	MOVD   $56, R23
	MOVD   $0, R24

beat:
	VXOR V0, V0, V0
	VXOR V1, V1, V1
	VXOR V2, V2, V2
	VXOR V3, V3, V3
	VXOR V4, V4, V4
	VXOR V5, V5, V5
	VXOR V6, V6, V6
	VXOR V7, V7, V7
	MOVD R10, R14
	MOVD R11, R15

credits:
	MOVD $15, R16
	CMP  R15, R16
	BGE  2(PC)
	MOVD R15, R16
	SUB  R16, R15
	MOVD R16, CTR
	GER(22, 23, 0)
	GER(22, 23, 1)
	GER(22, 23, 2)
	GER(22, 23, 3)
	GER(22, 23, 4)
	GER(22, 23, 5)
	GER(22, 23, 6)
	GER(22, 23, 7)
	PCALIGN $32

turn:
	MOVD   (R14), R17
	LXVDSX (R17)(R8), VS40
	LXVD2X (R14)(R20), VS42
	LXVD2X (R14)(R21), VS43
	LXVD2X (R14)(R22), VS44
	LXVD2X (R14)(R23), VS45
	VSRD   V8, V16, V9
	VSRD   V8, V17, V8
	VPDEPD V9, V18, V9
	VPDEPD V8, V18, V8
	GERPP(10, 9, 0)
	GERPP(11, 9, 1)
	GERPP(12, 9, 2)
	GERPP(13, 9, 3)
	GERPP(10, 8, 4)
	GERPP(11, 8, 5)
	GERPP(12, 8, 6)
	GERPP(13, 8, 7)
	ADD    $72, R14
	BDNZ   turn
	MFACC(0)
	MFACC(1)
	MFACC(2)
	MFACC(3)
	MFACC(4)
	MFACC(5)
	MFACC(6)
	MFACC(7)
	PCALIGN $32
	ROWS(0, V0, V4)
	ROWS(1, V1, V5)
	ROWS(2, V2, V6)
	ROWS(3, V3, V7)
	CMP R15, $0
	BNE credits
	HALVES(0, V0, V4)
	HALVES(1, V1, V5)
	HALVES(2, V2, V6)
	HALVES(3, V3, V7)
	BYTES(0, V0, V1, R4, R5)
	BYTES(2, V2, V3, R6, R7)
	ADD $8, R8
	ADD $8, R24
	ADD $-1, R9
	CMP R9, $0
	BNE beat
	RET
