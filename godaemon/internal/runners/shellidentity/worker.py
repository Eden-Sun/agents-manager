
import hashlib,json,os,re,secrets,stat,subprocess,sys,tempfile

BASH_LOGIN_FILES=('bash_profile','bash_login','profile')
ZSH_FILES=('zshenv','zprofile','zshrc','zlogin')
class Failure(Exception):
    def __init__(self,reason,backup_path=None,replaced=False): self.reason=reason; self.backup_path=backup_path; self.replaced=replaced
def fail(reason,backup_path=None,replaced=False): raise Failure(reason,backup_path,replaced)
def out(**v): sys.stdout.write(json.dumps(v,separators=(',',':'))+'\n')
def sha(data): return hashlib.sha256(data).hexdigest()
def fsync_dir(path):
    try: fd=os.open(path,os.O_RDONLY)
    except OSError: return
    try:
        try: os.fsync(fd)
        except OSError: pass
    finally:
        try: os.close(fd)
        except OSError: pass
def metadata_safe(path):
    # macOS 的 python3 沒有 os.listxattr（AttributeError 會一路變成 source_unknown，#1964：macOS 上整個 shell alias 刪除都走不通），
    # 改問系統的 /usr/bin/xattr（-s＝不跟 symlink）；有任何 xattr 一樣視為不安全。
    if sys.platform=='darwin':
        try:
            names=subprocess.run(['/usr/bin/xattr','-s',path],stdout=subprocess.PIPE,stderr=subprocess.DEVNULL,text=True,timeout=3,check=False)
        except Exception: return False
        if names.returncode!=0 or names.stdout.strip(): return False
    else:
        try:
            if os.listxattr(path,follow_symlinks=False): return False
        except OSError: return False
    if sys.platform=='darwin':
        try:
            result=subprocess.run(['/bin/ls','-lde',path],stdout=subprocess.PIPE,stderr=subprocess.DEVNULL,text=True,timeout=3,check=False)
        except Exception: return False
        lines=result.stdout.splitlines()
        if result.returncode!=0 or not lines or '+' in lines[0].split()[0]: return False
    return True
def safe_home():
    h=os.environ.get('HOME') or os.path.expanduser('~')
    absolute=os.path.abspath(h)
    if not h or os.path.realpath(absolute)!=absolute: fail('source_unknown')
    st=os.stat(absolute,follow_symlinks=False)
    if not stat.S_ISDIR(st.st_mode) or st.st_uid!=os.geteuid() or st.st_mode & 0o022 or not metadata_safe(absolute): fail('source_unknown')
    return absolute,st.st_uid
def check_shell_location(home):
    shell=os.environ.get('SHELL','')
    if os.path.basename(shell)=='zsh':
        if 'ZDOTDIR' in os.environ:
            zdot=os.environ.get('ZDOTDIR','')
            zdot_abs=os.path.abspath(zdot) if zdot else ''
            if not zdot_abs or zdot_abs!=home or os.path.realpath(zdot_abs)!=home: fail('unsupported_zdotdir')
def read_startup(home,name,read_text=True):
    p=os.path.join(home,'.'+name)
    try: st=os.lstat(p)
    except FileNotFoundError: return None
    if stat.S_ISLNK(st.st_mode): return {'text':None,'symlink':True,'regular':False,'mode':stat.S_IMODE(st.st_mode),'uid':st.st_uid,'nlink':st.st_nlink}
    if not stat.S_ISREG(st.st_mode) or st.st_size>1048576:
        return {'text':None,'symlink':False,'regular':False,'mode':stat.S_IMODE(st.st_mode),'uid':st.st_uid,'nlink':st.st_nlink}
    if st.st_uid!=os.geteuid() or st.st_nlink!=1 or st.st_mode & (0o022|0o7000):
        return {'text':None,'symlink':False,'regular':True,'mode':stat.S_IMODE(st.st_mode),'uid':st.st_uid,'nlink':st.st_nlink}
    if not metadata_safe(p):
        return {'text':None,'symlink':False,'regular':True,'mode':stat.S_IMODE(st.st_mode),'uid':st.st_uid,'nlink':st.st_nlink}
    if not read_text:
        return {'text':None,'symlink':False,'regular':True,'mode':stat.S_IMODE(st.st_mode),'uid':st.st_uid,'nlink':st.st_nlink}
    fd=os.open(p,os.O_RDONLY|getattr(os,'O_NOFOLLOW',0))
    try:
        now=os.fstat(fd)
        if (now.st_dev,now.st_ino)!=(st.st_dev,st.st_ino): fail('unsafe_file')
        data=b''
        while True:
            chunk=os.read(fd,65536)
            if not chunk: break
            data+=chunk
            if len(data)>1048576: fail('source_unsupported')
    finally: os.close(fd)
    try: text=data.decode('utf-8')
    except UnicodeDecodeError: fail('source_unsupported')
    return {'text':text,'symlink':False,'regular':True,'mode':stat.S_IMODE(st.st_mode),'uid':st.st_uid,'nlink':st.st_nlink}
def target_path(home,profile):
    if profile not in ('bashrc','zshrc'): fail('source_unknown')
    return os.path.join(home,'.'+profile)
def read_target(home,profile):
    p=target_path(home,profile)
    try: st=os.lstat(p)
    except FileNotFoundError: fail('source_unknown')
    if stat.S_ISLNK(st.st_mode) or not stat.S_ISREG(st.st_mode) or st.st_nlink!=1 or st.st_uid!=os.geteuid() or st.st_mode & (0o022|0o7000):
        fail('unsafe_file')
    if not metadata_safe(p): fail('unsafe_file')
    fd=os.open(p,os.O_RDONLY|getattr(os,'O_NOFOLLOW',0))
    try:
        opened=os.fstat(fd)
        if (opened.st_dev,opened.st_ino)!=(st.st_dev,st.st_ino): fail('unsafe_file')
        data=b''
        while True:
            chunk=os.read(fd,65536)
            if not chunk: break
            data+=chunk
            if len(data)>1048576: fail('source_unsupported')
    finally: os.close(fd)
    return p,st,data
def backup_dir(home):
    current=home
    for part in ('.config','agents-manager','shell-alias-backups'):
        current=os.path.join(current,part)
        try: os.mkdir(current,0o700)
        except FileExistsError: pass
        st=os.lstat(current)
        if stat.S_ISLNK(st.st_mode) or not stat.S_ISDIR(st.st_mode) or st.st_uid!=os.geteuid() or st.st_mode & 0o022:
            fail('backup_failed')
        if not metadata_safe(current): fail('backup_failed')
        if part=='shell-alias-backups' and stat.S_IMODE(st.st_mode)!=0o700:
            fail('backup_failed')
    return current
def make_backup(home,profile,data,requested_path=None):
    directory=backup_dir(home)
    backup=requested_path or os.path.join(directory,os.path.basename(profile)+'-'+secrets.token_hex(16)+'.bak')
    if os.path.dirname(backup)!=directory or not re.fullmatch(re.escape(profile)+r'-[0-9a-f]{32}\.bak',os.path.basename(backup)): fail('backup_failed')
    fd=os.open(backup,os.O_WRONLY|os.O_CREAT|os.O_EXCL|getattr(os,'O_NOFOLLOW',0),0o600)
    created=os.fstat(fd)
    try:
        os.fchmod(fd,0o600)
        view=memoryview(data)
        while view:
            n=os.write(fd,view)
            if n<=0: fail('backup_failed',backup)
            view=view[n:]
        os.fsync(fd)
    except Exception:
        try: os.close(fd)
        except OSError: pass
        try:
            now=os.lstat(backup)
            if (now.st_dev,now.st_ino)==(created.st_dev,created.st_ino): os.unlink(backup)
        except OSError: pass
        fail('backup_failed')
    else: os.close(fd)
    try:
        now=os.lstat(backup)
        if (now.st_dev,now.st_ino)!=(created.st_dev,created.st_ino) or not stat.S_ISREG(now.st_mode) or now.st_nlink!=1 or now.st_uid!=os.geteuid() or stat.S_IMODE(now.st_mode)!=0o600:
            fail('backup_failed')
        if not metadata_safe(backup) or sha(read_backup(home,profile,backup))!=sha(data): fail('backup_failed')
    except Exception:
        try:
            now=os.lstat(backup)
            if (now.st_dev,now.st_ino)==(created.st_dev,created.st_ino): os.unlink(backup)
        except OSError: pass
        fail('backup_failed')
    try:
        dfd=os.open(directory,os.O_RDONLY)
        try: os.fsync(dfd)
        finally: os.close(dfd)
    except Exception: fail('backup_failed',backup)
    return backup
def write_temp(p,st,data):
    fd,tmp=tempfile.mkstemp(prefix='.agm-shell-alias-',dir=os.path.dirname(p))
    try:
        os.fchown(fd,st.st_uid,st.st_gid)
        os.fchmod(fd,stat.S_IMODE(st.st_mode))
        view=memoryview(data)
        while view:
            n=os.write(fd,view)
            if n<=0: fail('commit_failed')
            view=view[n:]
        os.fsync(fd)
    except Exception:
        os.close(fd)
        try: os.unlink(tmp)
        except OSError: pass
        raise
    os.close(fd)
    return tmp
def prepare_backup(home,profile,expected_sha,candidate,requested_path=None):
    p,st,old=read_target(home,profile)
    if sha(old)!=expected_sha: fail('file_changed')
    backup=make_backup(home,profile,old,requested_path)
    # Catch an edit made while the durable backup was being written. The backup is retained and
    # only returned once it has been reopened and verified; the startup file is still untouched.
    _,now_st,now=read_target(home,profile)
    if sha(now)!=expected_sha or (now_st.st_dev,now_st.st_ino)!=(st.st_dev,st.st_ino): fail('file_changed',backup)
    return backup,sha(candidate)
def syntax_check(shell,path,backup):
    if os.path.basename(shell) not in ('bash','zsh') or not os.path.isabs(shell): fail('unsupported_shell',backup)
    try:
        result=subprocess.run([shell,'-n',path],stdin=subprocess.DEVNULL,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,timeout=8,check=False)
    except Exception: fail('syntax_check_failed',backup)
    if result.returncode!=0: fail('syntax_check_failed',backup)
def commit_if_unchanged(home,profile,expected_sha,data,backup_path,candidate_sha):
    old_backup=read_backup(home,profile,backup_path)
    if sha(old_backup)!=expected_sha: fail('backup_mismatch',backup_path)
    if sha(data)!=candidate_sha: fail('candidate_changed',backup_path)
    p,st,old=read_target(home,profile)
    if sha(old)!=expected_sha or old!=old_backup: fail('file_changed',backup_path)
    tmp=None
    try:
        tmp=write_temp(p,st,data)
        syntax_check(os.environ.get('SHELL',''),tmp,backup_path)
        # Best-effort recheck of bytes and inode. The check-to-rename interval is not a kernel CAS.
        _,current_st,current=read_target(home,profile)
        if sha(current)!=expected_sha or (current_st.st_dev,current_st.st_ino)!=(st.st_dev,st.st_ino):
            fail('file_changed',backup_path)
        os.replace(tmp,p); tmp=None
        fsync_dir(os.path.dirname(p))
        return sha(data)
    except Failure as e:
        if tmp:
            try: os.unlink(tmp)
            except OSError: pass
        if e.backup_path is None: e.backup_path=backup_path
        if e.reason=='commit_failed' and os.path.exists(p):
            try:
                with open(p,'rb') as f: e.replaced=sha(f.read())==candidate_sha
            except Exception: pass
        raise
    except Exception:
        if tmp:
            try: os.unlink(tmp)
            except OSError: pass
        # `os.replace` may already have happened if directory fsync failed. Report that fact
        # only when a fresh content read matches this operation's candidate digest.
        try:
            with open(p,'rb') as f: replaced=sha(f.read())==candidate_sha
        except Exception: replaced=False
        fail('commit_failed',backup_path,replaced)
def read_backup(home,profile,path):
    directory=backup_dir(home)
    expected_dir=os.path.abspath(directory)
    absolute=os.path.abspath(path or '')
    if os.path.dirname(absolute)!=expected_dir or not re.fullmatch(r'(bashrc|zshrc)-[0-9a-f]{32}\.bak',os.path.basename(absolute)):
        fail('restore_conflict',path)
    try: st=os.lstat(absolute)
    except FileNotFoundError: fail('restore_conflict',path)
    if stat.S_ISLNK(st.st_mode) or not stat.S_ISREG(st.st_mode) or st.st_nlink!=1 or st.st_uid!=os.geteuid() or stat.S_IMODE(st.st_mode)!=0o600 or not metadata_safe(absolute):
        fail('restore_conflict',path)
    fd=os.open(absolute,os.O_RDONLY|getattr(os,'O_NOFOLLOW',0))
    try:
        opened=os.fstat(fd)
        if (opened.st_dev,opened.st_ino)!=(st.st_dev,st.st_ino): fail('restore_conflict',path)
        data=b''
        while True:
            chunk=os.read(fd,65536)
            if not chunk: break
            data+=chunk
            if len(data)>1048576: fail('restore_conflict',path)
    finally: os.close(fd)
    return data
def restore(home,profile,path,candidate_sha):
    old=read_backup(home,profile,path)
    p,st,current=read_target(home,profile)
    if sha(current)!=candidate_sha: fail('restore_conflict',path)
    tmp=None
    try:
        tmp=write_temp(p,st,old)
        # Conditional rollback is also best-effort; external edits remain possible before replace.
        _,now_st,now=read_target(home,profile)
        if sha(now)!=candidate_sha or (now_st.st_dev,now_st.st_ino)!=(st.st_dev,st.st_ino):
            fail('restore_conflict',path)
        os.replace(tmp,p); tmp=None
        fsync_dir(os.path.dirname(p))
    except Failure:
        if tmp:
            try: os.unlink(tmp)
            except OSError: pass
        raise
    except Exception:
        if tmp:
            try: os.unlink(tmp)
            except OSError: pass
        fail('restore_failed',path)
def snapshot(home):
    shell=os.path.basename(os.environ.get('SHELL',''))
    files={}
    if shell=='bash':
        for name in BASH_LOGIN_FILES:
            files[name]=read_startup(home,name)
            if files[name] is not None: break
        files['bashrc']=read_startup(home,'bashrc')
        files['bash_aliases']=read_startup(home,'bash_aliases',False)
    elif shell=='zsh':
        files={name:read_startup(home,name) for name in ZSH_FILES}
    return files
try:
    req=json.load(sys.stdin)
    home,uid=safe_home()
    if os.path.abspath(req.get('expected_home',''))!=home: fail('host_home_changed')
    check_shell_location(home)
    action=req.get('action')
    if action=='snapshot':
        out(ok=True,home=home,shell=os.environ.get('SHELL',''),home_uid=uid,files=snapshot(home))
    elif action=='prepare':
        backup,candidate_sha=prepare_backup(home,req.get('profile'),req.get('expected_sha256'),req.get('candidate','').encode('utf-8'),req.get('backup_path'))
        out(ok=True,backup_path=backup,candidate_sha256=candidate_sha)
    elif action=='verify_backup':
        data=read_backup(home,req.get('profile'),req.get('backup_path'))
        if sha(data)!=req.get('expected_sha256'): fail('backup_mismatch',req.get('backup_path'))
        out(ok=True,backup_path=req.get('backup_path'),candidate_sha256=sha(req.get('candidate','').encode('utf-8')))
    elif action=='commit':
        candidate_sha=commit_if_unchanged(home,req.get('profile'),req.get('expected_sha256'),req.get('candidate','').encode('utf-8'),req.get('backup_path'),req.get('candidate_sha256'))
        out(ok=True,backup_path=req.get('backup_path'),candidate_sha256=candidate_sha,replaced=True)
    elif action=='restore':
        restore(home,req.get('profile'),req.get('backup_path'),req.get('candidate_sha256'))
        out(ok=True)
    else: fail('source_unknown')
except Failure as e:
    out(ok=False,reason=e.reason,backup_path=e.backup_path,replaced=e.replaced)
except Exception:
    out(ok=False,reason='source_unknown')
