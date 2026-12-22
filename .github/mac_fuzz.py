# usage: fuzz.py old|new seconds ; real wrapper code, each shell and locale as the login shell AND the inner sh
import subprocess,sys,os,random,re,time,shutil,collections,tempfile
MAC=sys.platform=="darwin"
sys.path.insert(0,"skills/ajx/lib" if MAC else "/r/skills/ajx/lib")
from ajx import wrapper_prefix as wp
SH={"bash5":"bash","bash32":"/w/b32/bash-3.2.57/bash","dash":"dash","tcsh":"tcsh","zsh":"zsh","ksh":"ksh","mksh":"mksh","fish":"fish"}
L="zh_CN.gb18030 zh_CN.gbk zh_TW.big5 zh_HK.big5hkscs ja_JP.shiftjis ja_JP.windows31j ko_KR.johab ko_KR.uhc ja_JP.eucjp zh_TW.euctw C.utf8 C".split()
if MAC:
    SH={k:"/bin/"+k for k in("bash","sh","zsh","dash","ksh","tcsh")}
    L="zh_CN.GB18030 zh_CN.GBK zh_CN.GB2312 zh_TW.Big5 zh_HK.Big5HKSCS ja_JP.SJIS ja_JP.eucJP en_US.UTF-8 C".split()
SHOW=os.environ.get("SHOW","/w/show")
seed=int(sys.argv[2]) if len(sys.argv)>2 else 1; secs=float(sys.argv[1]); rnd=random.Random(seed)
for k in("LC_ALL","LC_CTYPE","LANG"): os.environ.pop(k,None)
CH="第中文号年月日çéüñĀ한글テストあЖΩ✓—“”…中級銀行\u0080\u07ff\u0800\uffff\U0001f460\U00020060"
BIT=["; touch RAN; ","`touch RAN`","$(touch RAN)","'",'"',"\\","\n","!","{a,b}","{","}","%s","%"," ","$HOME","|","&&","~","*","#","0","7","81","30","a","Z","@","[","^","_","-","/",".",":","\t","\x01","\x7f","\r","\n\n","-"]
def text():
    n=rnd.choice((1,2,3,4,6,10)); o=""
    for _ in range(n):
        r=rnd.random()
        if r<.45: o+=rnd.choice(CH) if rnd.random()<.6 else chr(rnd.choice((rnd.randrange(0x80,0x800),rnd.randrange(0x4e00,0x9fff),rnd.randrange(0xac00,0xd7a3))))
        elif r<.65: o+=rnd.choice("0123456789")
        else: o+=rnd.choice(BIT)
        if rnd.random()<.03: o+=chr(0xdc80+rnd.randrange(128))
    return o
root=tempfile.mkdtemp(dir=None if MAC else "/tmp"); bad=collections.Counter(); ran=collections.Counter(); eg={}; n=0; t=time.time()
inner={}
for k,b in ({k:v for k,v in SH.items() if k!="tcsh"} if MAC else {"bash5":"bash","bash32":SH["bash32"],"dash":"dash","zsh":"zsh","ksh":"ksh","mksh":"mksh"}).items():
    d=f"{root}/{k}"; os.mkdir(d); os.symlink(shutil.which(b),d+"/sh"); inner[k]=d
while time.time()-t<secs:
    argv=[SHOW]+[text() for _ in range(rnd.choice((1,2,3,5)))]
    pre=rnd.choice(([],["cd /tmp &&"],["bash","-c"],["sh","-c"]))
    full=wp.Prefix({"prefix":["ssh","h",*pre]}).command(argv,{})[2:]
    line=" ".join(full)
    for s in SH:
        l=rnd.choice(L) if rnd.random()<.8 else L[1 if MAC else 0]; i=rnd.choice(list(inner))
        cwd=root+"/c"; os.makedirs(cwd,exist_ok=True)
        e={**os.environ,rnd.choice(("LC_ALL","LC_ALL","LC_CTYPE","LANG")):l,"PATH":inner[i]+":"+os.environ["PATH"]}
        a=[SH[s],"-f","-c",line] if s in("tcsh","zsh") else [SH[s],"-c",line]
        if pre[:1]==["cd /tmp &&"]: cwd2="/tmp"
        else: cwd2=cwd
        r=subprocess.run([os.fsencode(x) for x in a],cwd=cwd,capture_output=True,env=e,timeout=30,stdin=subprocess.DEVNULL); n+=1
        want=b"".join(os.fsencode(x)+b"\0" for x in argv[1:])
        k=(s,"sh="+i if ("sh -c" in line) else "", l, "pre" if pre else "")
        if r.stdout!=want: bad[k]+=1; eg.setdefault(k,(argv[1:],line[:300],r.stderr[:200],r.stdout[:200]))
        for f in(cwd,"/tmp"):
            if os.path.exists(f+"/RAN"): os.remove(f+"/RAN"); ran[k]+=1
print("runs",n,"changed",sum(bad.values()),"RAN",sum(ran.values()))
agg=collections.Counter()
for k,v in bad.items(): agg[(k[0],k[1],k[2])]+=v
for k,v in agg.most_common(30): print(v,k)
print("RAN by", collections.Counter({(k[0],k[1],k[2]):v for k,v in ran.items()}))
for k in [k for k in eg if k in ran][:3] or list(eg)[:3]: print(k,eg[k][0],eg[k][2:])
