# Minimal MIPS R3000 disassembler for reading a PS-X EXE inside GAME.DAT (development utility only).
import struct
R=['zero','at','v0','v1','a0','a1','a2','a3','t0','t1','t2','t3','t4','t5','t6','t7','s0','s1','s2','s3','s4','s5','s6','s7','t8','t9','k0','k1','gp','sp','fp','ra']
class Exe:
    def __init__(s, data, hdr=0x60000):
        s.d=data; s.hdr=hdr
        s.pc0,s.gp,s.taddr,s.tsize=struct.unpack_from('<4I',data,hdr+0x10)
        s.base=hdr+0x800
    def off(s,a): return s.base+(a-s.taddr)
    def addr(s,o): return s.taddr+(o-s.base)
    def word(s,a): return struct.unpack_from('<I',s.d,s.off(a))[0]
    def inrange(s,a): return s.taddr<=a<s.taddr+s.tsize
def sx(v): return v-0x10000 if v&0x8000 else v
def dis(w, pc):
    op=w>>26; rs=(w>>21)&31; rt=(w>>16)&31; rd=(w>>11)&31; sh=(w>>6)&31; fn=w&63; imm=w&0xffff; si=sx(imm)
    if w==0: return 'nop'
    if op==0:
        names={0:'sll',2:'srl',3:'sra',4:'sllv',6:'srlv',7:'srav',8:'jr',9:'jalr',12:'syscall',13:'break',16:'mfhi',18:'mflo',24:'mult',25:'multu',26:'div',27:'divu',32:'add',33:'addu',34:'sub',35:'subu',36:'and',37:'or',38:'xor',39:'nor',42:'slt',43:'sltu'}
        n=names.get(fn,'sp%d'%fn)
        if fn in (0,2,3): return f'{n} {R[rd]},{R[rt]},{sh}'
        if fn==8: return f'jr {R[rs]}'
        if fn==9: return f'jalr {R[rd]},{R[rs]}'
        if fn in (16,18): return f'{n} {R[rd]}'
        if fn in (24,25,26,27): return f'{n} {R[rs]},{R[rt]}'
        return f'{n} {R[rd]},{R[rs]},{R[rt]}'
    if op==1: return f'{["bltz","bgez"][rt&1]}{"al" if rt&16 else ""} {R[rs]},{pc+4+si*4:#x}'
    if op in (2,3): return f'{["j","jal"][op-2]} {((pc+4)&0xf0000000)|((w&0x3ffffff)<<2):#x}'
    if op in (4,5): return f'{["beq","bne"][op-4]} {R[rs]},{R[rt]},{pc+4+si*4:#x}'
    if op in (6,7): return f'{["blez","bgtz"][op-6]} {R[rs]},{pc+4+si*4:#x}'
    n={8:'addi',9:'addiu',10:'slti',11:'sltiu',12:'andi',13:'ori',14:'xori',15:'lui'}.get(op)
    if n:
        if op==15: return f'lui {R[rt]},{imm:#x}'
        return f'{n} {R[rt]},{R[rs]},{si if op in (8,9,10,11) else imm:#x}' if op>=12 else f'{n} {R[rt]},{R[rs]},{si}'
    n={32:'lb',33:'lh',34:'lwl',35:'lw',36:'lbu',37:'lhu',38:'lwr',40:'sb',41:'sh',42:'swl',43:'sw',46:'swr'}.get(op)
    if n: return f'{n} {R[rt]},{si}({R[rs]})'
    if op==16: return 'cop0 %08x'%w
    if op==18: return 'cop2 %08x'%w
    return '.word %08x'%w
def listing(exe,a,n):
    return '\n'.join('%08x: %08x  %s'%(a+4*i,exe.word(a+4*i),dis(exe.word(a+4*i),a+4*i)) for i in range(n))
def refs(exe, target):
    # find lui/addiu or lui/ori pairs forming target (within 32 instructions)
    hi=(target+0x8000)>>16 if True else 0; lo=target&0xffff; out=[]
    hi_o=target>>16
    for a in range(exe.taddr, exe.taddr+exe.tsize, 4):
        w=exe.word(a)
        if w>>26==15 and (w&0xffff) in (hi, hi_o):
            rt=(w>>16)&31
            for b in range(a+4, min(a+128, exe.taddr+exe.tsize), 4):
                v=exe.word(b); op=v>>26
                if ((v>>21)&31)==rt and ((op==9 and ((w&0xffff)<<16)+sx(v&0xffff)==target) or (op==13 and ((w&0xffff)<<16)|(v&0xffff)==target) or (op in (35,37,33,36,32,43,41,40) and ((w&0xffff)<<16)+sx(v&0xffff)==target)):
                    out.append((a,b)); break
    return out
