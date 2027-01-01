"""One ask of one run as a Markdown text for a tracker or a coding agent (`ajx export --ask ID --format issue`).

The text is made to be pasted somewhere public, so every string taken from the run is treated as data:

- it goes through the export's path relabeling, then through a pattern mask (private keys, tokens and
  passwords, account and user names, home folders, e-mail addresses); each masked piece leaves a marker
  that names its kind, and the hits are counted per kind;
- control and bidirectional-override characters become U+FFFD; long text is cut with a marker;
- it is only ever written inside a code fence longer than any backtick run it holds, or a code span, so
  it cannot end its block, mention a name, or become a link.

The mask works by pattern only. It never reads the environment or a credential file, it can miss a
secret, and it keeps the rest of the command output: the text must be read before it is posted.
Nothing here opens a network connection or files anything.
"""

import base64
import itertools
import json
import os
import re
from pathlib import Path

from . import issue_left, issue_names
from .envcheck import task_outcome, verdict_doubt
from .export import ExportError, _repair, load_rules, make_dest, rewrite_paths

ASK_ID = re.compile("ASK-[0-9]{1,9}")
_ANY_CASE_ASK_ID = re.compile("[Aa][Ss][Kk]-[0-9]{1,9}")
MASK_KINDS = ("private key", "secret", "account", "user", "email")
MAX_LINES, HEAD_LINES, TAIL_LINES = 20, 12, 7   # a cut block keeps 12 + marker + 7 lines
MAX_LINE = 200          # characters kept of one line
MAX_SPAN = 200          # characters kept of a one-line value (title, product, ids)
WRAP = 100              # prose is wrapped to this width inside its block
MAX_PART = 10000        # characters read at each end of a longer text
MAX_EVENTS = 5          # evidence events shown in full
MAX_LISTED = 20         # further event ids named
READ_FIRST = """> **Read this whole text once before you post it.** AJX cannot know every secret: a password, a token or a key
> may still stand below. Take it out by hand, then delete this note.
"""
FOLLOW_UP = "ajx ci trial.toml --output <new-folder>"


def _ci(word):
    """A case-insensitive spelling of an ASCII word, the same bytes for Python's and Go's engines."""
    return "".join(f"[{c.upper()}{c.lower()}]" if c.isalpha() else re.escape(c) for c in word)


_NAME = "[A-Za-z0-9_.-]{0,40}"   # bounded: an unbroken run of any length is still read in linear time
_SECRET_WORDS = "(?:" + "|".join([_ci("password"), _ci("passwd"), _ci("passphrase"), _ci("secret"), _ci("token"),
                                  "(?:" + "|".join(_ci(w) for w in ("api", "access", "private", "signing", "encryption", "auth", "account",
                                                              "master", "database"))
                                  + ")[_-]?" + _ci("key"), _ci("cookie"), _ci("session") + "[_-]?" + _ci("id")]) + ")"
# Short names that only count right before the separator: DB_PASS=, Pwd=, sig=, auth= (not passed: or author:).
_EXACT_WORDS = "(?:" + "|".join(_ci(w) for w in ("pass", "pwd", "signature", "sig", "auth")) + ")"
# user, username, user.name, account_id ...: not user-agent or --user-data.
_ACCOUNT_WORDS = ("(?:" + "|".join([_ci("user"), _ci("login"), _ci("account"), _ci("owner")]) + ")(?:[_.-]?(?:"
                  + _ci("name") + "|" + _ci("id") + "))?")
_SEP = "\\\\{0,8}[\"']?\\]?[ \\t]*[:=][ \\t]*"
_QUOTED = "(?:\"(?:[^\"\\\\\\n]|\\\\[^\\n])*\"|'[^'\\n]*')[^ \\t\\n,;})\\]]*"   # with what is glued to the closing quote
# What is hidden before the rules run: in quotes, in no quotes, in quotes that are escaped (then the rest of a line
# may be the same text, and goes with it).
_HIDDEN, _HIDDEN_BARE, _HIDDEN_ESCAPED = "\ue001", "\ue002", "\ue003"
_ANY_HIDDEN, _OUR_SIGN = re.compile("[\ue001-\ue003]"), re.compile("[\ue001-\ue005]")
_GONE = "[\ue001\ue003][^ \\t\\n,;})\\]\\\\]*"
# After name= or name: a quoted value, a YAML block, the rest of the line, or else the next line: when in doubt, mask.
_VALUE = "(?:\ue001[^ \\t\\n,;})\\]\\\\]*|" + _QUOTED + "|[|>][-+]?[ \\t]*\\n(?:[ \\t]+[^\\n]*\\n?)+|[^\\n]+|\\n[^\\n]+)"
# A value between escaped quotes, as in a JSON text inside a JSON text: \\"value\\".
_ESCAPED = "\\\\{1,8}\"[^\"\\\\\\n]*(?:\\\\{1,8}[^\"\\\\\\n][^\"\\\\\\n]*)*\\\\{1,8}\""
# A flag's value: quoted (to the end of the line when the quote stays open), on the next line after a
# shell line continuation, or one word. A word that
# starts with << opens a here-document or is <<<, and a lone < is a redirect: not a value. After { or [
# the value is somewhere inside: the rest of the line.
_FLAG_VALUE = "(?:" + _GONE + "|" + _QUOTED + "|" + _ESCAPED + "[^ \\t\\n\\]\\\\]*|\\\\{1,8}\"[^\\n]*|\"[^\"\\n]*|'[^'\\n]*|\\\\\\n[ \\t]*[^ \\t\\n]+|[{\\[][^\\n]*|(?:[^ \\t\\n\\]<]|<[^ \\t\\n\\]<])[^ \\t\\n\\]]*)"
# "user:pass word", in quotes as a whole.
_QUOTED_PAIR = ("(?:\"[^\"\\\\\\n:]{1,64}:(?:[^\"\\\\\\n]|\\\\[^\\n])*\"|'[^'\\n:]{1,64}:[^'\\n]*'"
                "|\\\\{1,8}\"[^\"\\\\\\n:]{1,64}:[^\"\\\\\\n]*(?:\\\\{1,8}[^\"\\\\\\n][^\"\\\\\\n]*)*\\\\{1,8}\")")
# The same as an item of a list; "http://host" is not a pair.
_LIST_PAIR = ("(?:\"[^\"\\\\\\n:]{1,64}:(?:[^\"\\\\\\n/]|\\\\[^\\n]|/[^\"/\\\\\\n])(?:[^\"\\\\\\n]|\\\\[^\\n])*\"|'[^'\\n:]{1,64}:(?:[^'\\n/]|/[^'/\\n])[^'\\n]*'"
              "|\\\\{1,8}\"[^\"\\\\\\n:]{1,64}:(?:[^\"\\\\\\n/]|/[^\"/\\\\\\n])[^\"\\\\\\n]*(?:\\\\{1,8}[^\"\\\\\\n][^\"\\\\\\n]*)*\\\\{1,8}\")")
# A command recorded as a list of arguments, ["--password", "value"]: the flag's closing quote and the
# comma, then the value as the next item of the list.
_BLANKS = "(?:[ \\t\\n]|\\\\[nt])*"   # also a line end written out, as in a JSON text
_ITEM_END = "\\\\{0,8}[\"']" + _BLANKS + "," + _BLANKS
# The next item may be a key of its own, "--with-token", "token": "value": then the value is that key's.
_KEY_ITEM = "\\\\{0,8}[\"'][^\"'\\\\\\n]{1,80}\\\\{0,8}[\"'][ \\t]*:[ \\t]*(?:\\n[ \\t]*)?"   # the value may stand on the next line
_FLAG_END = "(?:[ \\t]+(?:(?:(?:\\\\{3}|\\\\{6}|[`^]\\\\{1,2})(?:r\\\\{1,2})?n|[`^]\\n)[ \\t]*)?|" + _ITEM_END + "(?:" + _KEY_ITEM + ")?)"   # between a flag and its value; \ and a line end may be written out
_DASHES = "-{4,5} ?"
_KEY_WORDS = " [A-Za-z0-9 ]{0,40}" + _ci("private") + " " + _ci("key") + "[A-Za-z0-9 ]{0,40} ?-{4,5}"
_KEY_BLOCK = _DASHES + _ci("begin") + _KEY_WORDS
# A private key as the value of a name is masked whole, not only its first line.
_VALUE = ("(?:\\\\{0,8}[\"']?\\n?[ \\t]*" + _KEY_BLOCK + "(?:[\\s\\S]*?" + _DASHES + _ci("end") + _KEY_WORDS + "|[\\s\\S]*)|"
          + _VALUE + ")")
# The value of a name in the next item of a list, or in a "value" field beside a "name" field.
_PAIR_VALUE = "(?:" + _GONE + "|" + _QUOTED + "|" + _ESCAPED + "[^ \\t\\n,;})\\]\\\\]*)"
_PAIR_NAME = "(?:" + _ci("authorization") + "|" + _SECRET_WORDS + _NAME + "|-" + _ci("key") + ")"
_HOMES = "(/" + _ci("home") + "/|/" + _ci("users") + "/)"
_WIN_HOMES = "(\\\\{1,4}" + _ci("users") + "\\\\{1,4})"
_HOME_NAME = "[^/ \\t\\n\"'`:<>]+"
_WIN_NAME = "[^\\\\ \\t\\n\"'`:<>]+"
_S, _A, _U = "<secret removed>", "<account removed>", "<user removed>"
# Token shapes that are known by their prefix alone: the common ones, not a complete list.
_TOKENS = "(?:" + "|".join((
    "[sr]k_(?:live|test|prod)_[A-Za-z0-9]{10,}", "whsec_[A-Za-z0-9]{20,}",    # Stripe
    "hf_[A-Za-z0-9]{20,}",                                                    # Hugging Face
    "SG\\.[A-Za-z0-9_-]{16,}\\.[A-Za-z0-9_-]{16,}",                           # SendGrid
    "shp(?:at|ca|pa|ss)_[A-Za-z0-9]{20,}",                                    # Shopify
    "do[opr]_v1_[A-Za-z0-9]{20,}",                                            # DigitalOcean
    "pypi-Ag[A-Za-z0-9_-]{22,}", "npm_[A-Za-z0-9]{30,}", "dckr_pat_[A-Za-z0-9_-]{20,}",
    "gl(?:ptt|dt|rt)-[A-Za-z0-9_-]{20,}", "xapp-[0-9]-[A-Za-z0-9-]{20,}",           # GitLab, Slack
    "ya29\\.[A-Za-z0-9_-]{20,}", "GOCSPX-[A-Za-z0-9_-]{20,}",                 # Google
    "dapi[a-f0-9]{32}", "hvs\\.[A-Za-z0-9_-]{20,}", "AGE-SECRET-KEY-1[A-Z0-9]{20,}",
    "sntry[su]_[A-Za-z0-9_=+/-]{20,}", "glsa_[A-Za-z0-9]{32}_[A-Fa-f0-9]{8}", "NRAK-[A-Z0-9]{20,}",
    "PMAK-[A-Fa-f0-9]{24}-[A-Fa-f0-9]{20,}", "lin_api_[A-Za-z0-9]{20,}", "ATATT3[A-Za-z0-9_=-]{20,}",
    "pul-[a-f0-9]{40}", "dp\\.(?:pt|st|ct|sa|scim|audit)\\.[A-Za-z0-9]{20,}",
    "pscale_(?:tkn|pw|oauth)_[A-Za-z0-9_.=-]{20,}", "sbp_[a-f0-9]{40}", "ntn_[A-Za-z0-9]{20,}",
    "[0-9]{8,10}:AA[A-Za-z0-9_-]{33}",                                        # Telegram
    "gsk_[A-Za-z0-9]{20,}", "xai-[A-Za-z0-9]{20,}", "r8_[A-Za-z0-9]{20,}", "pplx-[A-Za-z0-9]{20,}",
)) + ")"
_TWELVE = "[0-9]{12}"
_UUID_HEAD = re.compile("[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-")   # 24 characters

# (kind, pattern, replacement). A pattern's first group, when it has one, is kept in front of the
# replacement. A rule with no kind keeps its match as it is, so that no later rule starts inside it.
# One pass over the text, leftmost match first, earlier rules first at the same place, so
# an inserted marker is never matched again. No lookaround, only explicit ASCII classes and bounded
# prefixes: Go's regexp gives the same matches and Python's stays linear on long unbroken text.
MASK_RULES = (
    ("private key", _KEY_BLOCK + "[\\s\\S]*?" + _DASHES + _ci("end") + _KEY_WORDS, "<private key removed>"),
    ("private key", _KEY_BLOCK + "[\\s\\S]*", "<private key removed>"),
    ("private key", _ci("private-lines") + "[\\s\\S]*", "<private key removed>"),
    ("", "://[^/ \\t\\n@:]{1,200}:[0-9]{1,5}/", ""),   # host:port/ is not a sign-in part
    ("secret", "(://)[^/ \\t\\n@]{0,100}:[^ \\t\\n]{0,300}@", _S + "@"),
    ("secret", "(://)[^/ \\t\\n@]{1,200}@", _S + "@"),
    ("secret", "(" + _ci("authorization") + _SEP + ")" + _VALUE, _S),
    ("secret", "(" + _ci("bearer") + "[ \\t]+)[A-Za-z0-9._~+/=-]{8,}", _S),
    ("secret", "(?:AKIA|ASIA)[A-Z0-9]{16}", _S),
    ("secret", "gh[pousr]_[A-Za-z0-9]{20,}", _S),
    ("secret", "github_pat_[A-Za-z0-9_]{20,}", _S),
    ("secret", "glpat-[A-Za-z0-9_-]{20,}", _S),
    ("secret", "sk-[A-Za-z0-9_-]{20,}", _S),
    ("secret", "xox[abeprs]-[A-Za-z0-9-]{10,}", _S),
    ("secret", "AIza[A-Za-z0-9_-]{35}", _S),
    ("secret", "eyJ[A-Za-z0-9_-]{8,500}\\.eyJ[A-Za-z0-9_-]{8,}\\.[A-Za-z0-9_-]*", _S),
    ("secret", "(--?" + _NAME + _SECRET_WORDS + _NAME + _FLAG_END + ")" + _FLAG_VALUE, _S),
    ("secret", "(--?" + _NAME + _EXACT_WORDS + _FLAG_END + ")" + _FLAG_VALUE, _S),
    ("secret", "(-u[ \\t]*)(?:" + _QUOTED_PAIR + "|(?:[^ \\t\\n:,]|,[^\"' \\t\\n:\\\\]){1,64}:" + _FLAG_VALUE + ")", _S),
    ("secret", "(-u" + _ITEM_END + ")" + _LIST_PAIR, _S),
    ("secret", "(" + _SECRET_WORDS + _NAME + _SEP + ")" + _VALUE, _S),
    ("secret", "(" + _EXACT_WORDS + _SEP + ")" + _VALUE, _S),
    # DATABASE_KEY=value, pw=value: up to the end of the word. A bare PRIMARY_KEY or CACHE_KEY names no secret.
    ("", "(?:^|[^A-Za-z0-9_])(?:PRIMARY|FOREIGN|SORT|PARTITION|CACHE)_KEY", ""),
    ("secret", "([A-Z0-9]_KEY" + _SEP + "|" + _ci("pw") + "=)(?:" + _GONE + "|" + _QUOTED + "|" + _ESCAPED + "|[^ \\t\\n\"';|&)\\\\=][^ \\t\\n\"';|&)\\\\]*)", _S),
    # A list with one argument on a line: - --password, - value.
    ("secret", "(-[ \\t]+[\"']?--?" + _NAME + "(?:" + _SECRET_WORDS + _NAME + "|" + _EXACT_WORDS + ")[\"']?[ \\t]*\\n[ \\t]*-[ \\t]+)[^- \\t\\n][^\\n]*", _S),
    # A header as a pair, 'X-Acme-Key', 'value', or as {"name": "Authorization", "value": "..."}.
    # When the next item is a key, "token", "refresh_token": "...", the value is that key's.
    ("secret", "(" + _PAIR_NAME + _ITEM_END + _KEY_ITEM + ")(?:" + _PAIR_VALUE + "|[{\\[][^\\n]*|[^ \\t\\n,;})\\]]+)", _S),
    ("secret", "(" + _PAIR_NAME + _ITEM_END + ")" + _PAIR_VALUE, _S),
    # A header whose name ends in -Key, whatever the vendor: X-Acme-Key: value.
    # Its line may go on after \\, and a private key that starts on it is masked whole.
    ("secret", "(-" + _ci("key") + "\\\\{0,8}[\"']?\\]?[ \\t]*:[ \\t]*)"
     + "(?:[^\\n]{0,300}?(?:\\\\\\n[^\\n]{0,300}?)?" + _KEY_BLOCK + "(?:[\\s\\S]*?" + _DASHES + _ci("end") + _KEY_WORDS + "|[\\s\\S]*)|"
     + _VALUE.replace("|[^\\n]+|", "|(?:\\\\\\n|[^\\n])+|") + ")", _S),
    ("account", "(--?" + _NAME + _ACCOUNT_WORDS + _FLAG_END + ")" + _FLAG_VALUE, _A),
    ("account", "(" + _ACCOUNT_WORDS + _SEP + ")" + _VALUE, _A),
    ("account", "(arn:aws[a-z-]{0,20}:[a-z0-9-]{0,40}:[a-z0-9-]{0,40}:)[0-9]{12}(?::[^ \\t\\n\"',]*)?", _A),
    ("", "[0-9]{13,}", ""),   # a longer number is not an account id
    ("account", _TWELVE, _A),   # but not the last group of a UUID: a request id is not an account id
    ("user", _HOMES + _HOME_NAME + " " + _HOME_NAME + "/", _U + "/"),   # a two-word name
    ("user", _HOMES + _HOME_NAME, _U),
    ("user", _WIN_HOMES + _WIN_NAME + " " + _WIN_NAME + "\\\\", _U + "\\"),
    ("user", _WIN_HOMES + _WIN_NAME, _U),
    ("email", "[^ \\t\\n@<>()\\[\\]\"',;:=/`]{1,64}@(?:[A-Za-z0-9-]+\\.)+[A-Za-z]{2,}", "<email removed>"),
)

# A word that is no flag and in front of one: add-generic-password -w value, "__token__", "-p", "value", and a line
# that a diff takes away, -sshpass -p value. Its name says secret, but the flag is not its value: a stop is put
# behind the name while the rules run, and taken out again.
_NOT_ITS_VALUE = re.compile("((?:(?:^|[^A-Za-z0-9_\\\\-]|\\\\[nrt])(?:[A-Za-z0-9_]{1,40}(?:-[A-Za-z0-9_]{1,40}){0,5}-passwords?|ldappasswd)|(?:^|\\n|\\\\n)-sshpass)|[\"'][A-Za-z0-9_][A-Za-z0-9_-]{0,60})((?:[ \\t]+|" + _ITEM_END + ")\\\\{0,8}[\"']?(?:-[A-Za-z]|--?[a-z][a-z-]{2,40})(?:[ \\t=]|\\\\{0,8}[\"']))")
_STOP = "\ue000"

_CUT_ALREADY = re.compile("\\.\\.\\. \\[([0-9]{1,15}) more chars\\]\\Z")
_MARKERS = "<(?:private key|secret|account|user|email) removed>"
_MARKER = re.compile(_MARKERS)
# Later passes, over the masked text. A rule is (kept)(value) or (kept)(value)(kept): the value becomes a
# secret marker. A rule with no group keeps its match as it is.
_EDGE = "(?:^|[^A-Za-z0-9_.-]|\\\\[nrt])"   # the command word does not sit inside another word; it may follow a written-out line end
_REST = "(?:[^\\n;|&]|\\\\\\n){0,200}?"   # the rest of one command
# First a value sent to a command that reads a password from its input: echo VALUE | docker login
# --password-stdin, and the same with <<< VALUE. After echo, a lone $VARIABLE holds no value and stays.
_READS_INPUT = "(?:" + "|".join([_ci(w) for w in ("stdin", "login", "passw", "passphrase", "secret", "token",
                                                    "credential", "kinit", "cryptsetup", "htpasswd", "ssh-add")]
                                + ["sudo(?:[ \\t]+-[A-Za-z]+(?:[ \\t]+[A-Za-z0-9_]+)?){0,4}[ \\t]+-[A-Za-z]*S", "-fd[ =]?0"]) + ")"
_ECHO = _EDGE + "(?:echo|printf)(?:[ \\t]+-[A-Za-z]+){0,4}[ \\t]+(?:[\"']?%s(?:\\\\n)?[\"']?[ \\t]+)?"
_VARIABLE = "\"?\\$\\{?[A-Za-z_][A-Za-z0-9_]*\\}?\"?"
_ECHOED = "(?:\"(?:[^\"\\\\\\n]|\\\\[^\\n])*\"|'[^'\\n]*'|\\\\[^\\n]|[^%s\\n|;&\"'\\\\])"   # a | inside quotes is no pipe
# The pipe may sit on the next line, and one more command may stand between: echo V | tee log | docker login.
_PIPED_INTO = "([ \\t]*(?:\\\\\\n[ \\t]*)?\\|&?[ \\t\\n]*(?:[^ \\t\\n;&][^\\n;&]{0,199}?)?" + _READS_INPUT + ")"
INPUT_RULES = (
    _ECHO + _VARIABLE + "[ \\t]*\\|",
    "(" + _ECHO + ")(" + _ECHOED % " \\t" + "(?:(?:" + _ECHOED % "" + "){0,198}?" + _ECHOED % " \\t" + ")?)" + _PIPED_INTO,   # from a word to a word
    "(" + _ECHO + ")([^ \\t\\n|;&](?:[^\\n|;&]{0,198}?[^ \\t\\n|;&])?)" + _PIPED_INTO,   # a quote left open
    # An unquoted value ends at a quote: the next item of a list is not part of it.
    "(" + _READS_INPUT + _REST + "<<<[ \\t]*)(\\$?" + _QUOTED + "|" + _ESCAPED + "|[^ \\t\\n;|&\"'\\\\]+)",
)
# The lines of a here-document for such a command, <<WORD to the line that is WORD, are masked in code.
_HERE_WORD = "<<-?[ \\t]*\\\\?[\"']?([A-Za-z_][A-Za-z0-9_]{0,30})[\"']?"
_HERE = re.compile(_READS_INPUT + _REST + _HERE_WORD + "[^\\n<]{0,60}?(\\n|\\\\n)|"
                   + _HERE_WORD + "[^\\n<]{0,200}?" + _READS_INPUT + "[^\\n<]{0,60}?(\\n|\\\\n)")   # cat <<EOF | docker login
_INDENT = re.compile("(?:[ \\t]|\\\\{1,8}t)*")
_HERE_LINES = 100   # how far the end word is looked for
# Then the password argument of everyday tools, by a table: a flag is read only for a tool that takes a
# password there (-p is a port for ssh and docker run, a parent folder for mkdir). One row: the names of the
# tools | words of which one must come before the flag | one-letter flags that may stand in the same word
# in front of the flag, curl -sSu | the flags. After a flag, * means that the value may also be glued to it
# (-pVALUE), + that it only can be, ~: that the value counts only with a ":" in it (user:password), and
# ~= that it is what follows the "=" (key=value). @secret is a word that names a secret, its value is the next
# word; @pair is NAME=value, whatever the name.
# The Go CLI holds the same table.
TOOLS = r"""
redis-cli valkey-cli keydb-cli redis-benchmark valkey-benchmark iredis | | cx | -a
mongosh mongo mongodump mongorestore mongoexport mongoimport mongostat mongotop mongofiles | | | -p*
mysql mysqldump mysqladmin mysqlimport mysqlcheck mysqlshow mysqlpump mysqlbinlog mysqlslap mysqlsh mysql_upgrade mysql_secure_installation | | ABCEHNTVXbcfinoqrstvw | -p+
mysql-dump mysql-admin mysql-import mysql-check mysql-show mysql-pump mysql-binlog mysql-slap | | ABCEHNTVXbcfinoqrstvw | -p+
mariadb mariadbdump mariadbadmin mariadbimport mariadbcheck mariadbshow mariadbbinlog mariadbslap | | ABCEHNTVXbcfinoqrstvw | -p+
mariadb-dump mariadb-admin mariadb-import mariadb-check mariadb-show mariadb-binlog mariadb-slap mariadb-backup mariadb-upgrade mariabackup | | ABCEHNTVXbcfinoqrstvw | -p+
mycli mydumper myloader cqlsh cypher-shell beeline hdbsql rabbitmqadmin rdesktop | | | -p*
couchbase-cli cbq cbimport cbexport cbbackupmgr elasticsearch-users ncftp ncftpget ncftpput ncftpls | | | -p*
psexec psexec64 altool yt-dlp youtube-dl evil-winrm netexec nxc crackmapexec smbmap hydra | | | -p*
airflow | users | | -p*
cbc cbc-cat cbc-n1ql cbc-pillowfight | | | -p* -P*
kcadm kcadm.sh kcadm.bat | set-password credentials | | -p*
sqlcmd bcp mssql-cli tsql osql isql mosquitto_pub mosquitto_sub mosquitto_rr ipmitool p4 | | | -P*
nodetool plink pscp psftp putty | | | -pw
influx | | | -p -t
vsql kadmin | | | -w*
ldapsearch ldapadd ldapmodify ldapdelete ldapmodrdn ldapwhoami ldapcompare ldapexop | | cnvxLMZCAINQ | -w*
ldappasswd | | cnvxLMZCAINQ | -w* -s* -a*
snmpget snmpgetnext snmpwalk snmpbulkget snmpbulkwalk snmpset snmptrap | | | -A* -X* -c*
smbclient rpcclient smbget smbcacls | | | -U*~%
lftp | | | -u*~,
curl | | 0123469afgGiIjJklLMnNOpqRsSvVZ# | -u*~: -U*~: -b*~= -E*~: --cert~: --proxy-cert~: --oauth2-bearer
http https httpie xh xhs | | vhbdjfFSIqcm | -a*
hey | | | -a*~:
ab | | kqdSVlri | -A*~: -P*~:
ctr | | | -u*~: --user~:
docker podman nerdctl buildah skopeo helm oc az cf crane gcrane regctl cosign notation ibmcloud bx hub | login | | -p*
oras | | | -p*
az | sql mysql postgres mariadb | | -p*
skopeo podman buildah crictl | | | --creds~: --src-creds~: --dest-creds~: --screds~: --dcreds~:
kubectl oc kustomize | secret | | --from-literal~=
aws | put-parameter | | --value
az | keyvault | | --value
gh | secret | | -b* --body
glab | login | | -t*
glab | variable | | -v* --value
flyctl doctl vercel anaconda | | | -t
fly | deploy secrets apps status logs ssh auth machine machines launch | | -t
fly flyctl doppler supabase heroku | secrets config:set config:add | | @pair
vault | put write patch | | @pair
npm pnpm yarn | set | | @secret
aws git npm pnpm yarn poetry pip composer bundle gcloud az gh glab firebase cargo | configure config | | @secret
setx doppler | | | @secret
twine | upload | | -p*
poetry | publish | | -p*
uv | publish | | -p* -t*
conan | login user | | -p*
dotnet nuget | push | | -k
dotnet | source | | -p
zip | | 0123456789ADFSTXdefghjklmoqruvwyz@ | -P*
unzip | | CDKLMTUVWXZabcfjlnopqtuvz: | -P*
7z 7za 7zr 7zz 7zzs p7zip | | | -p+
rar unrar | | | -p+ -hp+
unar lsar | | | -p* -password
openssl | | | -k -K -hmac -psk
pdftotext pdfinfo pdfimages pdffonts pdftoppm pdftocairo pdftohtml pdftops pdfdetach | | | -opw -upw
pdftk | | | user_pw owner_pw input_pw
ssh-keygen | | q | -N* -P*
security | unlock-keychain create-keychain | | -p*
security | set-keychain-password | | -o* -p*
security | import export | | -P*
security | add-generic-password add-internet-password | | -w*
security | set-key-partition-list | | -k*
useradd usermod | | mMrNUo | -p*
xfreerdp wlfreerdp xfreerdp3 wlfreerdp3 | | | /p:+
signtool | | | /p -p
nmcli | | | password
swaks | | | -ap
sendemail | | | -xp
sshpass | | veV | -p*
"""


_NAMED = {"@secret": "(?:[^-=\"'<][^=\"' \\t\\n<]{0,100})?(?:" + _SECRET_WORDS + "[^=\"' \\t\\n<]*|[_-]" + _ci("key") + "|" + _ci("oauth") + "[^=\"' \\t\\n<]*|_auth)$", "@pair": "[A-Za-z_][A-Za-z0-9_.-]{0,100}="}


class _Tool:
    def __init__(self, row, line):
        names, needs, letters, flags = [part.split() for part in line.split("|")]
        self.row, self.names, self.needs, self.flags = row, names, needs, []
        for flag in flags:
            flag, _, sep = flag.partition("~")
            mode = "*" if flag == "@pair" else flag[-1] if flag[-1] in "*+" else ""
            flag = flag.rstrip("*+")
            one = re.fullmatch("-[A-Za-z]", flag) and letters
            pattern = _NAMED.get(flag) or ("-[" + letters[0] + "]*" + flag[1] if one else re.escape(flag))
            self.flags.append((re.compile(pattern), flag, mode, sep))


_TOOLS = {}
for _row, _line in enumerate(TOOLS.strip().split("\n")):
    _tool = _Tool(_row, _line)
    for _word in _tool.names:
        _TOOLS.setdefault(_word, []).append(_tool)

_RUN = re.compile("[A-Za-z0-9_.-]+")   # a whole run: the name does not sit inside another word
_WRITTEN_BEFORE = re.compile("[nrt]-?|[0-9]{1,3}m")
# Between two words: blanks and line continuations (\ at a line end, ` in PowerShell, ^ in cmd), also written
# out as in a JSON text, where \ and a line end are three backslashes and an n (six in a JSON text inside another).
_BETWEEN = re.compile("(?:[ \\t]|[\\\\`^]\\n|(?:\\\\{3}|\\\\{6})(?:r\\\\{1,2})?n)*")
_BETWEEN_WRITTEN = re.compile("(?:[ \\t]|[\\\\`^]\\n|(?:\\\\{3}|\\\\{6}|[`^]\\\\{1,2})(?:r\\\\{1,2})?n|\\\\{1,8}t)*")
_ITEM_GAP = "(?:[ \\t\\n]|\\\\{1,8}[nrt])*"
_KEY_NAME = "\\\\{0,8}[\"'][A-Za-z_]{1,30}\\\\{0,8}[\"']" + _ITEM_GAP + ":" + _ITEM_GAP
# From one item of a list to the next. "command": "redis-cli", "args": ["-a", "value"] is one list too.
_TO_ITEM = re.compile(_ITEM_GAP + "(?:[,:]" + _ITEM_GAP + "(?:" + _KEY_NAME + "\\[" + _ITEM_GAP + "\\]" + _ITEM_GAP + "," + _ITEM_GAP + "){0,9}(?:" + _KEY_NAME + ")?|\\]" + _ITEM_GAP + "," + _ITEM_GAP + _KEY_NAME
                      + "|\\][ \\t]*\\n[ \\t]*args:[ \\t]*|\\)[ \\t\\n]*\\.args?\\([ \\t\\n&]*)(?:\\[" + _ITEM_GAP + ")?")
_TO_YAML_ITEM = re.compile("[ \\t]*(?:\\n|\\\\{1,8}n)(?:[ \\t]*args:[ \\t]*\\n)?[ \\t]*-[ \\t]+")   # Kubernetes: command: and args: are one list
_FOLDED = re.compile("(:[ \\t]*>[-+0-9]{0,2}[ \\t]*\\n)([ \\t]+[^\\n]*(?:\\n[ \\t]+[^\\n]*)*)")   # YAML: the lines under "command: >" are one
_ARGS_FIRST = re.compile("[\"']args[\"'][ \\t\\n]*:[ \\t\\n]*\\[[ \\t\\n]*([^\\[\\]]*)\\][ \\t\\n]*,[ \\t\\n]*[\"']command[\"'][ \\t\\n]*:[ \\t\\n]*[\"'](?:[^\"' \\t\\n]*/)?([A-Za-z0-9_.-]+)[\"']")   # {"args": [...], "command": "mysql"}
_YAML_ITEM = re.compile("(?:[^ \\t\\n\\\\]|\\\\+[^n\\n\\\\])+(?:[ \\t]+(?:[^ \\t\\n\\\\]|\\\\+[^n\\n\\\\])+)*")
_OPENS = re.compile("[A-Za-z$]{0,2}(\\\\{0,8})([\"'])")   # with a prefix, as in f"..." and b'...'
_CLOSES = re.compile("(?:\\\\{0,8}[\"'])+")
_NEXT_FIELD = re.compile("[)\\]} \\t]*[,:]")
_ANY_QUOTE = re.compile("\\\\*[\"']")
_STRING = {'"': re.compile("\"(?:[^\"\\\\\\n]|\\\\[^\\n])*\""), "'": re.compile("'(?:[^'\\\\\\n]|\\\\[^\\n])*'")}
_SHELL_STRING = {'"': _STRING['"'], "'": re.compile("'[^'\\n]*'(?:\\\\{1,8}''[^'\\n]*'){0,20}")}   # 'it'\\''s' is one word
# A single quote written inside single quotes: '\\'' and '"'"', which open and close a string of the inner command.
_INNER_QUOTE = re.compile("'\\\\{1,8}''|'\\\\{0,8}\"'\\\\{0,8}\"'")
_LONG_STRING = {'"': re.compile("\"(?:[^\"\\\\]|\\\\[\\s\\S]){0,1000}\""), "'": re.compile("'[^']{0,1000}'")}   # over more than one line
_PLAIN = re.compile("[^ \\t\\n;|&<$`\\\\\"']+")
_SUBSTITUTION = re.compile("\\$\\([^()\\n]*(?:\\([^()\\n]*\\)[^()\\n]*)*\\)")
_BACKTICKS = re.compile("`[^`\\n]*`")
_URL_PART = re.compile("&[A-Za-z0-9_.-]{1,40}=")   # the & of a URL that is not in quotes
_TO_FILE = re.compile("&>")
_GROUP = re.compile("\\[[^\\[\\]\\n]*(?:\\[[^\\[\\]\\n]*\\][^\\[\\]\\n]*)*\\]|\\([^()\\n]*(?:\\([^()\\n]*\\)[^()\\n]*)*\\)|\\{[^{}\\n]*(?:\\{[^{}\\n]*\\}[^{}\\n]*)*\\}")
_BARE_ITEM = re.compile("(?:" + _MARKERS + "|[^ \\t\\n,:{}()\\[\\]\"'\\\\])+")
_BACKSLASHES = re.compile("\\\\+")
_ONE_PORT = "(?:[0-9]{1,5}(?:-[0-9]{1,5})?|\\$\\{?[A-Za-z_][A-Za-z0-9_]*\\}?)"
_PORTS = re.compile("(?:[0-9.]{1,15}:|\\[[0-9A-Fa-f:]{2,40}\\]:)?" + _ONE_PORT + "?:" + _ONE_PORT + "(?:/[a-z]{3,4})?")   # -p 8080:80
_PLAIN_ITEMS = re.compile(",[ \\t]*")
_OTHER_QUOTES = re.compile("'\"[^\"\\\\\\n]*\"'|\"'[^'\\n]*'\"")   # -p'"value"', where the outer string stops for a moment
_BLANK = re.compile("[ \\t]+")
_RUNS_STRING = re.compile("-[a-z]{0,3}c")   # sh -c "...": another command
_PORT = re.compile("[0-9]{1,5}")
_MOST_STEPS = 40   # a word of more pieces than this is read to the end of its line, so that overlapping words stay cheap
_LONGEST = 300   # how far the end of such a string is looked for
_LIST_ENDS = ("&&", "||", ";", "|", "&")


def _string_end(text, at, slashes, quote, strings):
    """Where the string that opens at `at` ends, on the same line; -1 when it stays open. Its quotes may be
    escaped, as in a JSON text: then it ends at the next quote with as many backslashes."""
    if not slashes:
        match = strings[quote].match(text, at)
        return match.end() if match else -1
    end = text.find("\n", at)
    end = len(text) if end < 0 else end
    start = at = at + slashes + 1
    while True:
        at = text.find(quote, at, end)
        if at < 0:
            return -1
        first = at
        while first > start and text[first - 1] == "\\":
            first -= 1
        if at - first == slashes:
            return at + 1
        at += 1


def _line_end(text, at):
    end = text.find("\n", at)
    return len(text) if end < 0 else end


def _shell_word(text, at, inside):
    """(end of the word at `at`, start of the next word or -1), or None at the end of the command.
    `inside`: the quotes of the strings that the command stands in, each between blanks, where a line end may be
    written out ("": there are none, "?": not known). A quote that closes that string ends the word only: in "$(cat "a b")" and "..." + x + "..." the command goes on behind it."""
    i, size, after_string, steps = at, len(text), False, 0
    line_end = _line_end(text, at)
    while i < size:
        steps += 1
        if steps > _MOST_STEPS:
            return max(i, line_end), -1
        c, fresh = text[i], after_string
        after_string = False
        if c in " \t\n;|&":
            part = _URL_PART.match(text, i) if i > at else _TO_FILE.match(text, i)
            if not part:
                break
            i = part.end()
            continue
        if c == "," and fresh and text[i + 1:i + 2] in (" ", "\"", "'"):
            break   # 'a', 'b'
        if c in "$`":
            whole = _SUBSTITUTION.match(text, i) if c == "$" else _BACKTICKS.match(text, i) if i == at or text[i - 1] == "=" else None
            i = whole.end() if whole else i + 1
            continue
        if c == "<":
            marker = _MARKER.match(text, i)
            i = marker.end() if marker else i + (2 if text[i + 1:i + 2] == "&" else 1)
            continue
        slashes = 0
        if c == "\\":
            slashes = _BACKSLASHES.match(text, i).end() - i
            follows = text[i + slashes:i + slashes + 1]
            if slashes > 8 or follows not in ("\"", "'"):
                if follows in ("n", "r") and slashes in (3, 6) or inside and slashes <= 8 and follows in ("n", "r", "t"):
                    break
                if follows == "\n" and slashes % 2:
                    i += slashes - 1   # a line continuation ends the word
                    break
                # An odd one takes the next character with it, and so do two before a blank in a JSON text.
                i = min(size, i + slashes + (slashes % 2 or (bool(inside) and slashes == 2 and follows == " ")))
                continue
            c = follows
        if c not in "\"'":
            i = _PLAIN.match(text, i).end()
            if text[i - 1] == ">" and text[i:i + 1] in ("&", "|"):
                i += 1   # 2>&1 is not the end of the command
            continue
        # A quote: it opens a string, or it closes the one that the whole command stands in.
        after = i + slashes + 1
        follows = text[after:after + 1]
        starts = i == at or text[i - 1] == "="
        inner = _INNER_QUOTE.match(text, i)
        if inner:
            after = inner.end()
            end = text.find(inner.group(), after, min(line_end, after + _LONGEST))
            i, after_string = (end + len(inner.group()) if end >= 0 else max(after, line_end) if starts else after), True
            continue
        between = _OTHER_QUOTES.match(text, i) if not starts else None
        if between:
            i, after_string = between.end(), True
            continue
        if not starts and (inside == "?" or f" {text[i:after]} " in inside or _string_end(text, i, slashes, c, _SHELL_STRING) < 0):
            if follows == "" or follows in " \t\n,;|&)]}" or (inside and follows == "\\"):
                break
            if follows in "\"'" and not (fresh or text[i - 1] in "$:,%" or text[after + 1:after + 2] == c):
                break
        end = _string_end(text, i, slashes, c, _SHELL_STRING)
        if end < 0 and starts and not slashes:
            long = _LONG_STRING[c].match(text, i)
            end = long.end() if long else -1
        if end < 0:
            end = _line_end(text, i) if starts else after   # when in doubt, the rest of the line
        i, after_string = end, True
    if i == at:
        return None
    following = i
    closes = _CLOSES.match(text, i)
    if closes:
        following = closes.end()
        if _NEXT_FIELD.match(text, following):
            return i, -1
    elif text[i:i + 1] == ",":
        following += 1
    following = (_BETWEEN_WRITTEN if inside else _BETWEEN).match(text, following).end()
    return i, following if following > i else -1


def _list_item(text, at, _inside):
    """The same for the items of a list of arguments: ["redis-cli", "-h", cfg["host"], "-a", "value"]. An item
    is a string or an expression."""
    i = end = at
    for steps in itertools.count(1):
        if steps > _MOST_STEPS:
            return _line_end(text, at), -1
        blank = _BLANK.match(text, i)
        i = blank.end() if blank else i
        opens = _OPENS.match(text, i)
        if opens:
            i = _string_end(text, opens.start(1), len(opens.group(1)), opens.group(2), _STRING)
            if i < 0:
                return _line_end(text, at), -1
        else:
            piece = _BARE_ITEM.match(text, i) or _GROUP.match(text, i)
            if not piece:
                break
            i = piece.end()
        end = i
    if end == at:
        return None
    gap = _TO_ITEM.match(text, end)
    return end, gap.end() if gap else -1


def _yaml_item(text, at, _inside):
    """The same for a list with one argument on a line: - redis-cli, - -a, - value."""
    item = _YAML_ITEM.match(text, at)
    if not item:
        return None
    gap = _TO_YAML_ITEM.match(text, item.end())
    return item.end(), gap.end() if gap else -1


def _unquoted(text, start, end):
    opens = _OPENS.match(text, start)
    if not opens or opens.end() > end:
        return start, end
    quote = opens.group(1) + opens.group(2)
    closed = end - len(quote) >= opens.end() and text.endswith(quote, start, end)
    return opens.end(), end - len(quote) if closed else end


def _password_flag(tool, word):
    """(flag, separator, where the value starts in the word or -1 when it is the next word), or None."""
    if word == "-password" and word not in (flag for _, flag, _, _ in tool.flags):
        return None   # masked by its name
    for pattern, flag, mode, sep in tool.flags:
        match = pattern.match(word)
        if not match:
            continue
        rest = word[match.end():]
        if not rest:
            if mode != "+":
                return flag, sep, -1
        elif (mode or rest[0] == "=") and sep in rest[rest[0] == "=":]:
            return flag, sep, match.end() + (rest[0] == "=")
    return None


def _tool_spans(text, at, tool, next_word, inside, seen, spans):
    """Collect where the passwords of one command are; `at` is the first word after the tool's name. A string
    that may hold flags of the same command ("mysql " + " -pvalue", -ArgumentList "-uroot -pvalue") is read too."""
    more = [(at, not tool.needs, next_word, inside)]
    while more:
        _read_words(text, *more.pop(), tool, seen, spans, more)


def _read_words(text, at, met, next_word, inside, tool, seen, spans, more):
    def read(at):
        key = (next_word, inside, at)
        if key not in seen:
            seen[key] = next_word(text, at, inside) if at >= 0 else None
        return seen[key]
    plain, before = True, ""
    while at >= 0:
        # Two readings that meet at a word in the same state go on the same way.
        key = (tool.row, met, plain, next_word, inside, at)
        found = None if key in seen else read(at)
        if not found:
            return
        seen[key] = True
        found_at, (end, following) = at, found
        start, stop = _unquoted(text, at, end)
        word = text[start:stop]
        if word in _LIST_ENDS or (word == "mkdir" and before[:1] != "-"):
            return   # another command; docker exec mongo mkdir -p /data
        value = read(following)
        hit = _password_flag(tool, word) if met else None
        if met and not hit and value and following > end and text[following - 1] in "\"'" and text[following] not in ")]}":
            glued = next((f for _, f, mode, _ in tool.flags if f == word and mode == "+"), None)
            if glued:
                hit = glued, "", -1   # -p'\\"value\\"', a quote between the flag and its value
        if word[:5] == "-port" and plain and (
                _PORT.fullmatch(word[6:]) if word[5:6] == "=" else word == "-port" and value and _PORT.fullmatch(text, following, value[0])):
            hit = None   # connecting to mysql server -port 3306
        if not met:
            if word == "exec" and "login" in tool.needs:
                return   # docker exec c login -p root: `login` is a program in the container
            met = word in tool.needs
        elif not hit and tool.names[0] == "sshpass" and word[:1] != "-" and before not in ("-P", "-f", "-d"):
            return   # the command that sshpass starts
        last, plain, before, at = before, plain and word[:1] != "-", word, following
        if not hit:
            if next_word is not _yaml_item and start > found_at and (word[:1] in (" ", "\t") or " -" in word or word[:1] == "-" and " " in word) \
                    and not _RUNS_STRING.fullmatch(last):
                more.append((start + len(word) - len(word.lstrip(" \t")), met, _shell_word, inside or ("?" if next_word is _list_item else "")))
            continue
        flag, sep, cut = hit
        if cut >= 0:
            if not (flag == "-p" and _PORTS.fullmatch(word[cut:])):
                spans.append((start + (word.index("=", cut) + 1 if sep == "=" else cut), stop))
        elif value and (text[following] not in "<>" or _MARKER.match(text, following)):
            start, stop = _unquoted(text, following, value[0])
            word = text[start:stop]
            if flag == "@secret" and word[:2] == "--":
                continue   # aws configure get aws_secret_access_key --profile x
            if sep == "=" and sep in word:
                spans.append((start + word.index("=") + 1, stop))
            elif sep in word and not (flag == "-p" and _PORTS.fullmatch(word)):
                spans.append((following, value[0]))
            if word[:1] != "-":   # a value that looks like a flag is masked, and read as a flag too
                before, at = "", value[1]


def _tool_places(text):
    """Spans of the password argument of the tools in TOOLS, on a command line, in a command inside a string and in
    a list of arguments. Every name is read on its own, so a value read too far never hides the next command."""
    spans, seen, line_end, line_start, quote, opened, read_to = [], {}, -1, 0, -1, " ", 0
    text = _FOLDED.sub(lambda m: m.group(1) + m.group(2).replace("\n", " "), text)
    for run in _RUN.finditer(text):
        name, at = run.group().lower(), run.end()
        if text[at:at + 1] not in (" ", "\t", "\n", "\\", "\"", "'", "`", "^", ","):
            continue
        before = text[max(0, run.start() - 1):run.start()]
        if name[:1] == "-" and before in ("", "\n"):
            name = name[1:]   # a line that a diff takes away
        name = name[:-4] if name.endswith(".exe") else name
        # The letters in front may belong to a line end or a color code that is written out: \\nredis-cli, \\u001b[1mredis-cli.
        written = _WRITTEN_BEFORE.match(name) if before in ("\\", "[", ";") else None
        tools = _TOOLS.get(name) or (_TOOLS.get(name[written.end():]) if written else None)
        if not tools:
            continue
        if run.start() > line_end:
            line_end = _line_end(text, at)
            start = line_start = text.rfind("\n", 0, run.start()) + 1
            quotes = [q for q in (text.find("\"", start, line_end), text.find("'", start, line_end)) if q >= 0]
            quote = min(quotes) if quotes else line_end
            opened, read_to = " ", start
        for match in _ANY_QUOTE.finditer(text, read_to, run.start()):
            sign = f" {match.group()} "
            opened = opened[:opened.index(sign) + 1] if sign in opened else opened + sign[1:]
        read_to = run.start()
        inside, next_word = opened if quote < run.start() else "", _shell_word
        closes = _OPENS.match(text, at)
        if closes and closes.start(1) == at:
            at = closes.end()
            gap = _TO_ITEM.match(text, at)
            if gap:
                next_word, at = _list_item, gap.end()
        near = max(line_start, run.start() - 200)
        plain = text.rfind("[", near, run.start()) > text.rfind("]", near, run.start()) and _PLAIN_ITEMS.match(text, at)
        if plain:
            next_word, at = _list_item, plain.end()   # [redis-cli, -a, value]
        lines = _TO_YAML_ITEM.match(text, at)
        if lines and next_word is _shell_word:
            next_word, at = _yaml_item, lines.end()
        if next_word is _shell_word:
            gap = (_BETWEEN_WRITTEN if inside else _BETWEEN).match(text, at).end()
            if gap == at:
                continue
            at = gap
        for tool in tools:
            _tool_spans(text, at, tool, next_word, inside, seen, spans)
    for match in _ARGS_FIRST.finditer(text):
        for tool in _TOOLS.get(match.group(2).lower(), ()):
            _tool_spans(text, match.start(1), tool, _list_item, "?", seen, spans)
    return spans


def _values(text, start, end):
    """What the value there can be, to hide it wherever it stands: as a whole, or a word in it that looks made."""
    whole = issue_names.whole_values(text, start, end) + issue_names.plain_words(text[start:end]) + issue_names.key_rows(text[start:end])
    return whole + [word for word in issue_left.made_in(text[start:end]) if word not in whole and issue_names.stands_alone(word, False)]


def _hide(text, spans, found, marker=_S):
    """The text with a marker for each span; overlapping spans get one. What is a marker already stays."""
    out, last, i = [], 0, 0
    spans.sort()
    while i < len(spans):
        start, end = spans[i]
        while i < len(spans) and spans[i][0] <= end:
            found += _values(text, *spans[i])
            end = max(end, spans[i][1])
            i += 1
        if start == end or _MASKED_ALREADY.fullmatch(text, start, end):
            continue
        out.append(text[last:start] + (marker or (_HIDDEN if text[start] in "\"'" else _HIDDEN_ESCAPED if text[start] == "\\" else _HIDDEN_BARE)))
        last = end
    out.append(text[last:])
    return "".join(out)


# Then the token shapes that no name announces, where a word does not run into them.
TOKEN_RULES = (
    "(^|[^A-Za-z0-9]|\\\\[nrt])(" + _TOKENS + ")",   # \n: a line end written out, as in JSON
    "(hooks\\.slack\\.com/(?:services|workflows|triggers)/)([A-Za-z0-9/_+-]{20,})",
    "(api\\.telegram\\.org/(?:file/)?bot)([0-9]{5,}:[A-Za-z0-9_-]{20,})",
)
_LATER = tuple(re.compile("|".join(rules)) for rules in (INPUT_RULES, TOKEN_RULES))
_MASKED_ALREADY = re.compile("(?:" + _MARKERS + "|[\"'\\\\ \\t\\n])+")   # markers, quotes and a line continuation only


def _compile_mask():
    parts, table, index = [], [], 1
    for kind, pattern, replacement in MASK_RULES:
        groups = re.compile(pattern).groups
        parts.append("(" + pattern + ")")
        table.append((index, index + 1 if groups else None, kind, replacement, pattern == _TWELVE))
        index += 1 + groups
    return re.compile("|".join(parts)), table


_MASK, _MASK_TABLE = _compile_mask()


def _mask_here_documents(text, found):
    """Mask the lines between <<WORD and the line that is WORD, for a command that reads a password from
    its input. With no such line within _HERE_LINES lines the text stays as it is."""
    out, pos = [], 0
    for match in _HERE.finditer(text):
        if match.start() < pos:
            continue
        word, line_end = [g for g in match.groups() if g is not None]   # the line end is real or written out
        at, end = match.end(), -1
        for _ in range(_HERE_LINES):
            stop = text.find(line_end, at)
            first = _INDENT.match(text, at, len(text) if stop < 0 else stop).end()   # the tab of <<- may be written out
            line = (text[first:] if stop < 0 else text[first:stop]).rstrip(" \t")
            if line == word or (line.startswith(word) and line[len(word)] in "\"'\\"):
                end = at
                break
            if stop < 0:
                break
            at = stop + len(line_end)
        body = text[match.end():end - len(line_end)] if end > match.end() else ""
        if not body or _MASKED_ALREADY.fullmatch(body):
            continue
        found += _values(text, match.end(), end - len(line_end))
        out.append(text[pos:match.end()] + _S)
        pos = end - len(line_end)
    out.append(text[pos:])
    return "".join(out)


# A private key that a tool prints as plain text (openssl pkey -text, certtool -k): a label, then rows of hex pairs.
_KEY_GONE, _KEY_VALUE = "<private key removed>", "\ue005"   # the second is in front of a row that was hidden: where it stands again it goes after all rules
# This runs last, so that it can only hide more: a row can hold a marker already. Else it has 8 pairs or more: a MAC address and a time are shorter.
_KEY_ROW = ("(?:(?:[0-9A-Fa-f]{2}:[ \\t]*)+" + _S + "|[0-9A-Fa-f]{2}(?::[ \\t]*[0-9A-Fa-f]{2}){7,}(?::[0-9A-Fa-f]?)?|" + _S + "(?::[0-9A-Fa-f]{2})+:?)")
_KEY_LABEL = ("(?:" + _ci("priv") + "(?:" + _ci("ate") + ")?(?:[ _-]?(?:" + _ci("key") + "|" + _ci("exponent") + "))?|(?:" + _ci("prime") + "|" + _ci("exp") + "(?:" + _ci("onent") + ")?)[ _]?[0-9]{1,3}|"
              + _ci("coefficient") + "[0-9]{0,3}|" + _ci("dk") + ")(?: \\([0-9]{1,5} bits?\\))?[\"' \\t]*:")
_BEFORE_LABEL = "(^|\\n|[^A-Za-z0-9_]|\\\\t|:[0-9A-Fa-f]{2})"
_KEY_HERE = _KEY_LABEL + "[^0-9A-Za-z\\n]{0,40}" + _KEY_ROW + "(?:[ \\t]+" + _KEY_ROW + ")*"
_KEY_IN_LINE = re.compile(_BEFORE_LABEL + _KEY_HERE + "(?:[^0-9A-Za-z\\n]{0,40}" + _KEY_HERE + ")*")
_KEY_START = re.compile(_BEFORE_LABEL + "(?:" + _KEY_LABEL + "(?:(?:" + _S + ")?[^0-9A-Za-z]*|[\"'][ ,}].*)|" + _KEY_GONE + "[^0-9A-Za-z]*)$")
_KEY_ROWS, _KEY_LAST_ROW = re.compile(_KEY_ROW), re.compile("(?:.*[^0-9A-Za-z:=])?([0-9A-Fa-f]{2}(?::[0-9A-Fa-f]{2})*(?::[0-9A-Fa-f]?)?)(?:[^0-9A-Za-z]*|[\"'].*)")
_OTHER_LABEL, _DIGIT, _SEED = re.compile(":[^0-9A-Za-z]{0,20}$"), re.compile("[0-9]"), re.compile("(?:.*[^A-Za-z0-9_])?seed:[^0-9A-Za-z]*")
_LINE_END, _SIGNS = re.compile("(\\n|(?:\\\\{1,8}r)?\\\\{1,8}n)"), re.compile("[^0-9A-Za-z]*")   # a line end also written out, as in a JSON text


def _hide_printed_keys(text, found):
    """The text with one marker for the rows of hex below a private label, up to another label or the fourth line that is
    none. A row that follows another right away goes into its marker, with the private labels between them."""
    lines = _LINE_END.split(_KEY_IN_LINE.sub("\\1" + _KEY_GONE, text))
    out, first, kept, left, more, indent = [], None, "", 0, False, ""   # first: where in `out` the marker belongs; more: the last row ends with a colon
    for i in range(0, len(lines), 2):
        line, label = lines[i], _KEY_START.search(lines[i])
        if label:
            if first is None:
                first, kept = len(out), line[:label.end(1)]
            left, more, indent = 4, False, ""
        elif "ingerprint" in line:   # it is public
            first, left = None, 0
        elif left:
            rows = [row.span() for row in _KEY_ROWS.finditer(line)]
            last = _KEY_LAST_ROW.fullmatch(line) if not rows else None
            if last and (more or indent) and _DIGIT.sub("0", line[:last.start(1)]) == _DIGIT.sub("0", indent):   # below the others
                rows = [last.span(1)]
            if rows:
                if first is None:
                    first, kept = len(out), line[:rows[0][0]]
                rest = line[rows[-1][1]:]
                left, indent, more = 4, line[:rows[0][0]], line[rows[-1][1] - 1] in ":>" and bool(_SIGNS.fullmatch(rest))
                out[first:] = [kept + _KEY_GONE + rest, *lines[i + 1:i + 2]]
                continue
            if not _SIGNS.fullmatch(line) and not _SEED.fullmatch(line):
                first, left = None, 0 if _OTHER_LABEL.search(line) else left - (_S not in line)   # a row can be hidden whole
        out += lines[i:i + 2]
    left = "".join(out)
    found += [_KEY_VALUE + row for row in issue_left.HEX_ROW.findall(text) if text.count(row) > left.count(row)]
    return left


_HALF_ROW = re.compile("(?:^|[^0-9A-Za-z])((?:[0-9A-Fa-f]{2}[^0-9A-Za-z\n</@\"'%-]{1,6}){2,15}" + _S + "|" + _S + "(?:[^0-9A-Za-z\n</@\"'%-]{1,6}[0-9A-Fa-f]{2}){2,15})(?:[^0-9A-Za-z]|$)")


def _hide_bytes(text):
    """The text without the bytes that stand beside something hidden: they spell it once more. A dump goes whole, as a value
    can go on in the row below."""
    if not _MARKER.search(text):
        return text
    parts = _LINE_END.split(text)
    dump, last, hidden = [], -9, False

    def hide_dump():
        for i, end, _ in dump if hidden else ():
            parts[i] = parts[i][:end] + " " + _S
    for i in range(0, len(parts), 2):
        line = parts[i]
        row, marked = issue_left.dump_row(line), bool(_MARKER.search(line))
        goes_on = row and dump and i - last <= 4 and issue_left.next_row(dump[-1][2], row[1], parts[i - 2].strip() == "*")   # one line can stand between two rows
        if row and not goes_on:
            hide_dump()
            dump, hidden = [], False
        if row and (goes_on or row[4]):
            dump.append((i, row[0], row[1]))
            last, hidden = i, hidden or marked
        elif marked:
            for start, end in reversed(issue_left.byte_runs(line)):
                line = line[:start] + _S + line[end:]
            parts[i] = _HALF_ROW.sub(lambda m: m.group().replace(m.group(1), _S) if re.search("[A-Fa-f][0-9]|[0-9][A-Fa-f]", m.group(1).replace(_S, "")) else m.group(), line)
    hide_dump()
    return "".join(parts)


def mask(text, counts=None, found=None, named=False, known=()):
    """Replace what the patterns find with markers; count hits per kind in `counts`, and collect the values
    taken for a secret in `found`. `named`: the text is what a command that names a secret printed.
    `known`: values that are secret wherever they stand."""
    found = [] if found is None else found

    def sub(match):
        for outer, keep, kind, replacement, uuid_tail in _MASK_TABLE:
            if match.group(outer) is not None:
                if not kind or (uuid_tail and _UUID_HEAD.fullmatch(match.string, max(0, match.start() - 24), match.start())):
                    return match.group(0)
                kept = match.group(keep) if keep else ""
                value = match.group(0)[len(kept):]
                if kind == "secret":
                    found.extend(_values(match.string, match.start() + len(kept), match.end()))
                elif counts is not None:
                    counts[kind] = counts.get(kind, 0) + 1
                if kind == "account":   # Login: admin / V, --user app:V
                    found.extend(word for word in issue_left.made_in(value) if issue_names.stands_alone(word, False))
                    found.extend(issue_names.plain_words(value, True))   # Login: bob / V
                return kept + replacement
        return match.group(0)

    def later(match):
        groups = [g for g in match.groups() if g is not None]
        if not groups or _MASKED_ALREADY.fullmatch(groups[1]):
            return match.group(0)   # a rule that keeps its match, or an earlier pass has masked it
        start = match.start() + len(groups[0])
        found.extend(_values(match.string, start, start + len(groups[1])))
        return groups[0] + _S + "".join(groups[2:])
    text = shorten(text)
    before = text.count(_S)
    # What is hidden first is one character while the rules run, as they take a value up to the next blank.
    text = _OUR_SIGN.sub("\ufffd", text)
    found += issue_names.in_addresses(text)
    if not known:   # as they stand, before a rule for something else takes a part of one
        for span in _tool_places(text):
            found += _values(text, *span)
    for value in known:   # before any rule: a rule can hide a part of a value, and then the rest is no longer known
        text = text.replace(value, _HIDDEN_BARE)
    spans, runs = issue_names.phrases(text)
    found += runs
    text = _hide(text, spans, [], None)   # a piece of a phrase is no value of its own
    text = issue_names.join_groups(text)
    text = _hide(text, issue_names.structures(text), found, None)
    if _STOP not in text:
        text = _MASK.sub(sub, _NOT_ITS_VALUE.sub("\\1" + _STOP + "\\2", text)).replace(_STOP, "")
    else:
        text = _MASK.sub(sub, text)
    text = _ANY_HIDDEN.sub(_S, text)
    if "<<" in text:
        text = _mask_here_documents(text, found)
    if "|" in text or "<<<" in text:   # every input rule needs a | or a <<<
        text = _LATER[0].sub(later, text)
    alone = issue_names.lines_alone(text)
    text = _hide(text, _tool_places(text) + (_tool_places(alone) if alone != text else []), found)
    text = _LATER[1].sub(later, text)
    text = _hide(text, issue_names.nearby(text, named), found)
    text = text.replace(issue_names.GROUPED, " ")
    found += issue_names.left_behind(text)
    keys = text.count(_KEY_GONE)
    text = _hide_printed_keys(text, found)
    for value in known:
        if value[0] == _KEY_VALUE:
            text = text.replace(value[1:], _S)
    text = _hide_bytes(text)
    if counts is not None and text.count(_KEY_GONE) > keys:
        counts["private key"] = counts.get("private key", 0) + text.count(_KEY_GONE) - keys
    if counts is not None and text.count(_S) > before:
        counts["secret"] = counts.get("secret", 0) + text.count(_S) - before
    return text


def _bad_char(ch):
    o = ord(ch)
    return (o < 0x20 and ch not in "\n\t") or 0x7f <= o <= 0x9f or 0xd800 <= o <= 0xdfff \
        or o in (0x2028, 0x2029, 0xfffd) or 0x202a <= o <= 0x202e or 0x2066 <= o <= 0x2069


_COLOR = re.compile("\x1b\\[[0-9;?]{0,40}[A-Za-z]")


def clean(text):
    """Line ends as \\n; terminal color codes dropped; control, surrogate and bidirectional-override
    characters as one U+FFFD per run."""
    text = _COLOR.sub("", text.replace("\r\n", "\n").replace("\r", "\n").replace("\u00a0", " "))
    out, last_bad = [], False
    for ch in text:
        bad = _bad_char(ch)
        if not bad:
            out.append(ch)
        elif not last_bad:
            out.append("\ufffd")
        last_bad = bad
    return "".join(out)


def _keep(text, limit):
    """Where to cut `text` near `limit`: never inside a marker, which names what was masked."""
    for marker in _MARKER.finditer(text):
        if marker.start() < limit < marker.end():
            return marker.end()
    return limit


def _last(text, characters):
    """Just behind the last of the characters; 0 when there is none."""
    return max(map(text.rfind, characters)) + 1


def shorten(text):
    """A text from the run, ready for the mask. Its end may have been cut already ("... [N more chars]", when the
    run was recorded), in the middle of a secret that no longer looks like one: the piece in front of the cut goes.
    The middle of a very long text goes too, as little of it is shown and the mask reads all it is given."""
    cut = _CUT_ALREADY.search(text)
    if cut:
        at = _last(text[:cut.start()], " \t\n\"'`")
        text = f"{text[:at]}... [{int(cut.group(1)) + cut.start() - at} more chars]"
    if len(text) <= 2 * MAX_PART:
        return text
    head, tail = text[:MAX_PART], text[-MAX_PART:]
    head = head[:_last(head, " \t\n") or MAX_PART - 300]
    # Whole lines only, and not the first of them: its name may be on the other side.
    tail = tail[tail.find("\n", tail.find("\n") + 1) + 1:] if tail.count("\n") > 1 else ""
    return f"{head}\n[... {len(text) - len(head) - len(tail)} characters cut by ajx ...]\n{tail}"


def _cut_line(line):
    if len(line) <= MAX_LINE:
        return line
    keep = _keep(line, MAX_LINE)
    return f"{line[:keep]} [... {len(line) - keep} more characters cut by ajx]"


def cut(text):
    """At most MAX_LINES lines of at most MAX_LINE characters; what was dropped is said in place."""
    lines = text.strip("\n").split("\n")
    if len(lines) > MAX_LINES:
        dropped = len(lines) - HEAD_LINES - TAIL_LINES
        lines = lines[:HEAD_LINES] + [f"[... {dropped} lines cut by ajx ...]"] + lines[len(lines) - TAIL_LINES:]
    return "\n".join(_cut_line(line) for line in lines)


def wrap(text):
    """Prose wrapped to WRAP characters at spaces; line breaks kept."""
    out = []
    for line in text.split("\n"):
        current = ""
        for word in [w for w in re.split("[ \t]+", line) if w]:
            if current and len(current) + 1 + len(word) > WRAP:
                out.append(current)
                current = word
            else:
                current = current + " " + word if current else word
        out.append(current)
    return "\n".join(out)


def _longest_backticks(text):
    return max((len(run) for run in re.findall("`+", text)), default=0)


def fence(text):
    """A code block the text cannot close: its fence is longer than any backtick run inside."""
    ticks = "`" * max(3, _longest_backticks(text) + 1)
    return f"{ticks}text\n{text}\n{ticks}\n"


def span(text):
    """A one-line code span: the text cannot end it, mention a name or become a link."""
    text = re.sub("[ \t\n]+", " ", text).strip(" ")
    if len(text) > MAX_SPAN:
        text = text[:_keep(text, MAX_SPAN)] + "..."
    if not text:
        return "(not recorded)"
    ticks = "`" * (_longest_backticks(text) + 1)
    pad = " " if text.startswith("`") or text.endswith("`") else ""
    return f"{ticks}{pad}{text}{pad}{ticks}"


def _str(value):
    return value if isinstance(value, str) else ""


def _blank(value):
    return not _str(value).strip(" \t\n\r")


def _refuse_constant(name):
    raise ValueError(name)


def _number(text):
    return None   # no number is used here, and Python refuses to convert a very long one


def _loads(text):
    """json.loads with Go's limits: NaN and Infinity are not JSON; numbers of any length are."""
    return json.loads(text, parse_constant=_refuse_constant, parse_int=_number, parse_float=_number)


def _read_text(path):
    return path.read_bytes().decode("utf-8", errors="replace")


def _read_object(path):
    """The JSON object in a file, or None when it is missing, unreadable or something else."""
    try:
        data = _loads(_read_text(path))
    except (OSError, ValueError, RecursionError):
        return None
    return data if isinstance(data, dict) else None


def _read_events(path):
    """eid (cleaned, as the refs are) -> first event with that eid; lines that are not JSON objects are skipped."""
    events = {}
    try:
        text = _read_text(path)
    except OSError:
        return events
    for line in text.split("\n"):
        try:
            row = _loads(line)
        except (ValueError, RecursionError):
            continue
        if isinstance(row, dict) and isinstance(row.get("eid"), str):
            events.setdefault(clean(row["eid"]), row)
    return events


def _command(event):
    raw = event.get("input_raw")
    if isinstance(raw, dict) and isinstance(raw.get("command"), str) and raw["command"]:
        return raw["command"]
    return _str(event.get("input"))


_JSON_SIGNS = {"&": "\\u0026", "<": "\\u003c", ">": "\\u003e"}
_HTML_SIGNS = {"&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&#34;", "'": "&#39;"}


def _written(value):
    """The ways one value is written: as it is, in JSON, in a string of the shell or in one inside it, in YAML and SQL,
    in an address, in HTML, in base64."""
    json_text = value.replace("\\", "\\\\").replace('"', '\\"')
    shell_text = json_text.replace("$", "\\$").replace("`", "\\`")
    quoted = [text.replace("'", "'\"'\"'") for text in (value, shell_text)]
    encoded = base64.b64encode(value.encode("utf-8", "replace")).decode()
    return (value, json_text, shell_text, *quoted, quoted[0].replace("'", "'\"'\"'"), value.replace("'", "'\\''"), value.replace("'", "''"),
            "".join(_JSON_SIGNS.get(c, c) for c in json_text),
            "".join(c if c > "\x7f" or c.isalnum() or c in "-_.~" else "%%%02X" % ord(c) for c in value),
            "".join(_HTML_SIGNS.get(c, c) for c in value), encoded, encoded.rstrip("="))


def _known(found):
    """The values that were hidden, to hide them where no name stands beside them: each way they are written,
    and what they are when they are base64."""
    known = set()
    for value in found:
        if value[0] == issue_names.PLAIN:
            continue
        if value[0] == _KEY_VALUE:
            known.add(value)
            continue
        for blank in (" ", ""):
            known.update(_written(value.replace(issue_names.GROUPED, blank)))
        try:
            plain = base64.b64decode(value + "=" * (-len(value) % 4), validate=True).decode("ascii")
        except ValueError:
            continue
        known.update(_values(plain, 0, len(plain)))
    return sorted(known, key=lambda word: (-len(word), word))


class _Writer:
    """Collects the text; every run string passes through `quoted` on its way in."""

    def __init__(self, rules, known=()):
        self.rules, self.known, self.replacements, self.masked, self.found, self.parts = rules, known, {}, {}, [], []

    def quoted(self, text, named=False):
        return mask(rewrite_paths(clean(text), self.rules, self.replacements), self.masked, self.found, named, self.known)

    def add(self, text):
        self.parts.append(text)

    def span(self, text):
        return span(self.quoted(text))

    def block(self, text, prose=False, named=False):
        text = self.quoted(text, named)
        self.add(fence(cut(wrap(text) if prose else text)))

    def section(self, title, value):
        if not _blank(value):
            self.add(f"## {title}\n")
            self.block(value, prose=True)

    def event(self, eid, event):
        label = f"Event {self.span(eid)}"
        if event is None:
            self.add(f"{label}: not found in the run's events.\n")
        elif event.get("kind") == "tool":
            failed = ", failed" if event.get("is_error") is True else ""
            self.add(f"{label}, tool {self.span(_str(event.get('name')))}{failed}:\n")
            command = _command(event)
            if not _blank(command):
                self.block(command)
            else:
                self.add("Command: not recorded.\n")
            output = _str(event.get("output"))
            if not _blank(output):
                self.add("Output:\n")
                self.block(output, named=issue_names.names_secret(clean(command)))
            else:
                self.add("Output: none recorded.\n")
        elif not _blank(event.get("text")):
            self.add(f"{label}, the agent's note:\n")
            self.block(event["text"], prose=True)
        else:
            self.add(f"{label}: no command or text recorded.\n")


def _asks(run_dir):
    path = run_dir / "asks.json"
    if not path.is_file():
        raise ExportError(f"{run_dir.name}: cannot export an ask without asks.json in {run_dir} "
                          f"({_repair(run_dir, 'extract the asks first, with one or two reporter model calls', 'extract,measure,render')})")
    data = _read_object(path)
    if data is None:
        raise ExportError(f"{run_dir.name}: asks.json is unreadable in {run_dir}")
    asks = {}
    for ask in data.get("asks") if isinstance(data.get("asks"), list) else []:
        if isinstance(ask, dict) and isinstance(ask.get("id"), str) and ASK_ID.fullmatch(ask["id"]):
            asks.setdefault(ask["id"], ask)
    return asks


def ask_issue(run_dir, ask_id, *, home=None):
    """(text, summary) for one ask. summary: ask_id, replacements, masked, warnings.

    Raises ExportError when the run directory or asks.json is missing or unreadable, when the run has no
    asks, or when it has no ask with that id (the message names the ids it has).
    """
    run_dir = Path(run_dir)
    if not run_dir.is_dir():
        raise ExportError(f"run directory not found: {run_dir}")
    asks = _asks(run_dir)
    if not asks:
        raise ExportError(f"{run_dir.name}: no asks recorded in asks.json; there is nothing to export")
    if not _ANY_CASE_ASK_ID.fullmatch(ask_id):
        raise ExportError("an ask id looks like ASK-001")
    ask_id = ask_id.upper()
    if ask_id not in asks:
        raise ExportError(f"ask {ask_id} not found in {run_dir.name}; asks: {', '.join(asks)}")
    ask = asks[ask_id]
    rules, warnings = load_rules(run_dir, home)
    run = _read_object(run_dir / "run.json") or {}
    verify = _read_object(run_dir / "verify.json") or {}
    if verify.get("outcome"):  # the checks can have run again since
        run.update(task_outcome_verified=verify["outcome"], checks_with_auth_errors=verify.get("checks_with_auth_errors"),
                   checks_without_program=verify.get("checks_without_program"), check_notes=verify.get("check_notes"))
    state = _read_object(run_dir / "state.json") or {}
    events = _read_events(run_dir / "events.jsonl")

    # Twice: a value that the first pass takes for a secret beside its name is hidden everywhere in the second.
    w = _Writer(rules)
    _write_ask(w, ask_id, ask, run_dir.name, run, state, events)
    hidden = w.found
    w = _Writer(rules, _known(hidden))
    _write_ask(w, ask_id, ask, run_dir.name, run, state, events)
    masked = {kind: w.masked[kind] for kind in MASK_KINDS if w.masked.get(kind)}
    text = "\n".join(w.parts)
    return text, {"ask_id": ask_id, "replacements": w.replacements, "masked": masked,
                  "could_be_secret": issue_left.words_left(text, hidden) + issue_left.rows_left(text), "warnings": warnings}


def _write_ask(w, ask_id, ask, name, run, state, events):
    w.add(READ_FIRST)
    w.add(f"# {w.span(_str(ask.get('title')))}\n")
    product = run.get("product") if isinstance(run.get("product"), dict) else {}
    of = ""
    if not _blank(product.get("name")):
        of = f" of {w.span(product['name'])}"
        if not _blank(product.get("version")):
            of += f" version {w.span(product['version'])}"
    w.add(f"Ask `{ask_id}` from an AJX trial{of}, run {w.span(name)}. An agent used the product and "
          "this is what it asked for. Text in code blocks is quoted from the trial run; a marker such as "
          "`<secret removed>` stands for a value AJX masked.\n")
    execute = state.get("execute") if isinstance(state.get("execute"), dict) else {}
    stop = _str(run.get("task_stop_reason")) or _str(execute.get("stop_reason"))
    # "exit" is a worker that ended by itself with exit code 0; "completed" is what older demo reports hold.
    if stop == "unknown":  # the program that ran the worker elsewhere could not say
        w.add("Note: it is not known how the agent's run ended, so the evidence may be partial.\n")
    elif stop not in ("", "exit", "completed"):
        w.add(f"Note: the agent's run did not complete (stop reason {w.span(stop)}), so the evidence may be partial.\n")
    auth_errors = run.get("checks_with_auth_errors")
    verified = _str(task_outcome(run.get("task_outcome_verified"), state))
    doubt = verdict_doubt(None, auth_errors if isinstance(auth_errors, list) else None, state, run)
    if verified and doubt:
        w.add(f"Note: the task's verified outcome was {w.span(verified)} ({doubt}).\n")
    elif verified and verified != "succeeded":
        w.add(f"Note: the task's verified outcome was {w.span(verified)}.\n")

    w.section("Requested behavior", ask.get("requested_behavior"))
    w.section("What the agent saw", ask.get("how_observed"))
    w.section("Consequence", ask.get("consequence"))
    w.section("Workaround the agent used", ask.get("workaround"))

    refs = ask.get("event_refs") if isinstance(ask.get("event_refs"), list) else []
    refs = list(dict.fromkeys(clean(ref) for ref in refs if isinstance(ref, str)))
    failing = [ref for ref in refs if ref in events and events[ref].get("kind") == "tool"
               and events[ref].get("is_error") is True]
    others = [ref for ref in refs if ref not in failing]
    room = MAX_EVENTS
    w.add("## Failing command\n")
    if not failing:
        w.add("No failing command was recorded for this ask.\n")
    for ref in failing[:room]:
        w.event(ref, events[ref])
    room -= len(failing[:room])
    if others[:room]:
        w.add("## Other evidence from the run\n")
        for ref in others[:room]:
            w.event(ref, events.get(ref))
    hidden = (failing + others)[MAX_EVENTS:]
    if hidden:
        listed = ", ".join(w.span(ref) for ref in hidden[:MAX_LISTED])
        more = f" and {len(hidden) - MAX_LISTED} more" if len(hidden) > MAX_LISTED else ""
        w.add(f"Not shown here: {listed}{more}. They are in the run's events.jsonl.\n")

    w.section("Re-check", ask.get("verification"))
    w.add("## Follow-up trial\n")
    w.add("After the change, run the same trial again into a new output folder (the old folder only resumes "
          "its saved attempt), then look for this ask in the new run's asks. The command starts a new run of the "
          "agent, which can cost money:\n")
    w.add(fence(FOLLOW_UP))


def export_ask_issue(run_dir, dest, ask_id, *, home=None, force=False):
    """Write <dest>/<ASK-ID>-issue.md (dest created with parents), and <ASK-ID>-words.txt when `could_be_secret`
    is too long for the terminal; return the summary with `files` and `dest` added. Raises ExportError as
    ask_issue does, and when a file exists and `force` is false."""
    text, summary = ask_issue(run_dir, ask_id, home=home)
    dest = Path(dest)
    if dest.exists() and not dest.is_dir():
        raise ExportError(f"{dest} is not a directory")
    target = dest / f"{summary['ask_id']}-issue.md"
    left, words = summary["could_be_secret"], dest / issue_left.file_name(target.name)
    files = {target: text}
    if sum("key" not in item for item in left) > issue_left.MOST_TOLD or os.path.lexists(words):   # a list of an earlier export does not stay
        files[words] = issue_left.whole(left, target.name)
    for file in files:
        if os.path.lexists(file) and not force:
            raise ExportError(f"{file} exists; pass --force to overwrite it")
    make_dest(Path(run_dir), dest)
    for file, content in reversed(files.items()):   # the text last: with it comes the word to read it
        if file.is_symlink():   # never write through a link into another file
            file.unlink()
        file.write_text(content, encoding="utf-8")
        os.chmod(file, 0o644)
    return {**summary, "files": [file.name for file in files], "dest": str(dest)}
