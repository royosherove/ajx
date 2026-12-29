"""Names lead: find the value that belongs to a name such as password, token, secret or key, however the two
are written, for the issue text (see export_issue.py). internal/export/issue_names.go gives the same bytes.

Two readers over the text as a whole, both give spans to hide:

- `structures`: a value that the layout ties to a name, whatever the value is: a "value" field beside a "name"
  field, the lines under a name, a table column, an XML element, a Kubernetes Secret, an SQL statement;
- `nearby`: a word that looks like a secret (letters and digits mixed; no version, file name or id) on a line
  that names one, or just under it, or in what a command that names one printed; and a word that is random on
  its face, wherever it stands.

They hide too much rather than too little. The patterns have no lookaround and only explicit ASCII classes, so
Python's and Go's engines give the same matches; what is looked at around a name is bounded, so a long text
stays fast.
"""

import base64
import re

_LOWER = {c: c + 32 for c in range(65, 91)}   # A-Z only: the text keeps its length
_END = "\\Z"

_STRONG = ("(?:passw|passphrase|passcode|secret|token|credential|(?:api|access|private|signing|encryption|auth|account|master|database|client|storage"
           "|shared|service_role|unseal|secret|license)[ _.-]?key|cookie|session[_-]?id|contrase[^ \t\n:=]{1,3}|mot de passe|requirepass|masterauth|securestring)")
# These name a secret only as a word of their own: DB_PASS, x.pwd.
_SHORT = "pass|pwd|pw|pword|pswd|pin|pat|psk|dsn|creds?|otp|hmac|jwt|salt|privkey|mnemonic|kennwort|senha|wachtwoord|rootpw|connection[_-]?string"
_OWN = "(?:^|[^a-z])(?:%s)(?:" + _END + "|[^a-z])"
_NAME = re.compile(_STRONG + "|" + _OWN % _SHORT + "|[a-z0-9][ _-]key(?:" + _END + "|[^a-z])")
# Near these a word that looks like a secret is taken for one.
_NEAR = re.compile(_STRONG + "|" + _OWN % (_SHORT + "|auth|login|logging in|keys?|bearer|basic|seeds?|seeded|nonce|unseal|sid|sig|signature|identified by|b?crypt"
                                           "|get[a-z]*connection|[a-z]*connect|netrc|pgpass|webhooks?|obscure|encrypt|decrypt|admin|authinfo|fernet") + "|basicauth|superuser|sshpass|send_?keys|fill[(]|playwright-cli|agent-browser")
_CAMEL_KEY = re.compile("[a-z0-9]Keys?(?:" + _END + "|[^a-z])")
# A command that names a secret: what it prints may be one.
_SHOWS = re.compile(_STRONG + "|netrc|pgpass|id_rsa|id_ed25519|kubeconfig|config view|" + _OWN % (_SHORT + "|env|key|auth[.]json"))

# What a tool puts in front of a line: a diff, `grep -n`, a numbered listing. It is read as blanks.
_INDENT = "[ \t\u2192]*"
_PREFIX = re.compile("(^|\n)([+]|[A-Za-z0-9_./-]{1,200}:[0-9]{1,7}:|[ \t]*[0-9]{1,7}\u2192|[ \t]*[0-9]{1,3}[)] )")
_DIFF = re.compile("(?:^|\n)(?:[+]|@@ )")
_WRITTEN = re.compile("\\\\{1,8}[nrt]")   # a line end or tab that is written out, as in a JSON text
_REMOVED = re.compile("(^|\n)-")
_REMOVED_ALONE = re.compile("(^|\n)-([A-Za-z]{2})")

_QUOTED = "(?:\"(?:[^\"\\\\\n]|\\\\[^\n])*\"|'(?:[^'\\\\\n]|\\\\[^\n]|'')*'|`[^`\n]*`|\\\\{1,8}\"[^\"\\\\\n]*\\\\{1,8}\")"
_VALUE = "(?:" + _QUOTED + "|[^ \t\n\"'`,;(){}<>|\u2502\u2551\\[\\]\\\\][^ \t\n\"'`,;(){}<>|\u2502\u2551\\[\\]]*)"
_SEP = "\\\\{0,8}[\"']?[ \t]*(?:=>|:=|[:=])[ \t]*"
_VALUE_FIELD = re.compile("(?:^|[^a-z0-9])((?:parameter|string|new |field|env)?[_-]?value|default|secretstring|secretbinary|plaintext|result)"
                          + _SEP + "(?:\n" + _INDENT + ")?(" + _VALUE + ")")
_NAME_FIELD = re.compile("(?:^|[^a-z0-9])(?:[a-z]{0,20}[_-]?name|parameterkey|key|variable|field)" + _SEP)
# Values and keys that say what a secret is, not what it holds.
_PLAIN = re.compile("[\"'\\\\ ]*(?:true|false|null|none|nil|undefined|string|number|boolean|object|array|integer|required|optional|[0-9]{1,3}|[{\\[(|>]?[-+]?)[\"'\\\\ ,]*")
_ABOUT = re.compile("[\"' ]*(?:type|description|name|format|title|kind|sensitive|required|enabled|id|file|external|driver|path|[$]ref|secretname|secretkeyref|valuefrom|key"
                    "|namespace|labels|version|resolved|integrity|license|engines|dependencies|dev|funding|provider|model|timeout|ttl|expires|expires_in|region|algorithm|issuer|audience|annotations|metadata|in|example|minlength|maxlength|[a-z]{0,20}(?:name|path|file|id|url|type))[\"' ]*")
_CAMEL_SIGNED = re.compile("[a-z0-9]Keys?[0-9]{0,2}" + _SEP + "(" + _VALUE + ")")
_IN_ADDRESS = re.compile("://[^/ \t\n?]*" + _END)   # https://x-access-token:V@host has a rule of its own
_OTHER_KEY = re.compile("(?:cache|primary|foreign|sort|partition|public|object|map)[ _-]?key")
_INNER = re.compile("(?:^|[^a-z0-9_.-])[a-z0-9_.-]{0,40}(?:" + _STRONG + "|authorization|pass|pwd|auth|sig|signature|user|username|login|account|owner)[a-z0-9_.-]{0,40}\\\\{0,8}[\"']?\\]?[ \t]*[:=]")
_KEY_1 = re.compile("[\"' ]*key[0-9]*[\"' ,]")
_BLANK_LINE = re.compile("\n[ \t]*\n")
_NEXT_ENTRY = re.compile("\n[ \t]*(?:-[ \t]|\n)|[}]")

# NAME = VALUE for the names that the rules in export_issue.py do not know, and NAME TYPE = "VALUE".
_SIGNED = re.compile("(?:(" + _STRONG + "[a-z0-9_.-]{0,40}|(?:^|[^a-z])(?:" + _SHORT + ")[0-9]{0,2})|[a-z0-9][ _-]key[0-9]{0,2})[*]{0,2}" + _SEP + "[*]{0,2}(" + _VALUE + ")")
_DECLARED = re.compile(_STRONG + "[a-z0-9_]{0,40}[ \t][^\n\"'=:]{1,40}=[ \t]*(" + _QUOTED + ")")
# "Password for bob: V", "V is the password", an answer to a prompt, a value sent to a file or a hash.
_LAST = re.compile("(passw|passphrase|" + _STRONG + ")[^\n]{0,100}(?:[:?]|[ \t]is|[ \t]to)[ \t]+(" + _VALUE + ")[.]?[ \t]*(?:\n|" + _END + ")")
_FIRST = re.compile("[ \t](?:is|as)[ \t]+(?:(?:the|your|my|our|a|an|its)[ \t]+)?(?:[a-z]+[ \t]+)?" + _STRONG)
_WORD_BEFORE = re.compile("(?:" + _QUOTED + "|[^ \t\n\"'`,;()]+)[ \t]*" + _END)
_SENT = re.compile("(?:^|[^a-z0-9_])(?:echo|printf)[ \t]+(?:-[a-z]+[ \t]+)?(" + _VALUE + ")[ \t]*(?:>>?|[|])[ \t]*([^\n|]{1,200})")
_HASHES = re.compile("sha[0-9]|md5|base64|openssl|mkpasswd|bcrypt|argon")
_ANSWERED = re.compile("expect[^\n]{0,200}(?:assw|passphrase|token|secret)[^\n]{0,60}\n[ \t]*send[^\n\"]{0,20}(\"[^\"\n]*\")|>[ \t]*auth[ \t]+(?:[^ \t\n]+[ \t]+)?([^ \t\n]+)[ \t]*(?:\n|" + _END + ")")
_TYPED = re.compile("(?:type|fill|send_?keys|setvalue|presssequentially)[(][ \t]*(" + _QUOTED + ")")
_BLOCK = re.compile("(" + _INDENT + ")(-[ \t]+)?[^\n:=(/]{0,80}?(?:" + _STRONG + "|" + _OWN % _SHORT + ")[^\n:=(/]{0,40}(?::=|[:=])[ \t]*(?:([|>])[-+0-9]{0,3}|([(\\[{]))?[ \t]*")
_STATEMENT = re.compile("[ \t\u2192]*(?:if|elif|for|while|def|class|with|switch|case|fn|func|function|else|try|return)[ \t(]")
_ENTRY = re.compile("(" + _INDENT + "(?:-[ \t]+)?)(?:([\"']?[a-z0-9_.$ /-]{1,60}[\"']?)[ \t]*(?:=>|[:=])(?:[ \t]+|" + _END + "))?([^\n]*)")
_FLAG_NEXT = re.compile("(?:^|[ \t\n\"'])--?[a-z0-9-]{0,40}(?:" + _STRONG + "|pass|pwd|pw)[a-z0-9-]{0,40}[\"']?[ \t]*(?:\\\\\n" + _INDENT + "([^ \t\n<][^ \t\n]*)|\n" + _INDENT + "-[ \t]+([^- \t\n][^\n]*))")

_SECRET_KIND = re.compile("kind[\"']?[ \t]*:[ \t]*[\"']?secret(?:" + _END + "|[^a-z])")
_DATA = re.compile("(" + _INDENT + ")[\"']?(?:string)?data[\"']?[ \t]*:[ \t]*[{]?[ \t]*")
_DATA_INLINE = re.compile("[\"'](?:string)?data[\"'][ \t]*:[ \t]*([{][^{}\n]*[}])")
_FIELD = re.compile(":[ \t]*(" + _QUOTED + "|[^ \t\n,\"'{}]+)")

_ELEMENT = re.compile("<([^<>\n]{1,200})>([^<>]+)</")
_NEXT_ELEMENT = re.compile("</[^<>\n]{1,60}>[ \t\n]*<[^<>/\n][^<>\n]{0,60}>([^<>]+)</")

_BARS = re.compile("[|\u2502\u2551]+")
_COMMA = re.compile(",")
_WIDE = re.compile("[ \t]{2,}|\t")
_RULE, _RULED = re.compile("[-=+| \t:\u2500-\u257f]+"), re.compile("[-=\u2500-\u257f]{2}")

_EACH_DAY = (
    "(?:with|that|this|must|will|does|when|file|files|name|names|type|types|value|values|field|fields|store|manager"
    "|error|errors|failure|invalid|valid|wrong|incorrect|empty|again|limit|limits|usage|count|counts|refresh|auth|login|user|users|username|found|only|here|below|above"
    "|true|false|null|none|string|bytes|text|data|list|create|update|show|help|rotate|then|before|after|policy|server|service|request|response|header|headers|cookie"
    "|token|tokens|secret|secrets|password|passwords|passphrase|provider|input|output|prompt|hash|hashes|scope|scopes|expiry|exists|mismatch|should|because|which|your"
    "|into|over|size|parser|stream|bucket|first|last|next|also|keys|side|where|would|could|cannot|flag|flags|option|options|argument|instead|without|good|fine|from"
    "|pass|fail|success|done|okay|opaque|page|form|link|reset|change|strength|length|hidden|blank|there|have|were|been|than|more|same|both|every|some|config|client|code|codes)")
_ORDINARY = re.compile("[a-z]+(?:ed|ing|ion|ions|able|ly|less|ment)|[a-z]{1,3}|" + _EACH_DAY)
_EACH_DAY = re.compile(_EACH_DAY)
_NAME_ALONE = re.compile("[ \t\"'`*]*[^ \t\"'`*$<>:=,|\u2502\u2551]{1,40}(?: [^ \t\"'`*$<>:=,|\u2502\u2551]{1,20}){0,3}[ \t\"'`*:=]*")
_NAME_LAST = re.compile(_STRONG + "|^(?:keys?|value|hash|string|id|" + _SHORT + "|[0-9]+|data)" + _END)
_HEADING = re.compile("[ \t\"]*[a-z][a-z0-9_ -]{0,30}[ \t\"]*")
# A date, a count, a version, a duration, the path of a file.
_DATE = re.compile("[0-9]{4}-[0-9]{2}-[0-9]{2}.*|[0-9]{1,3}|[0-9]+[ \t]+[-+]*|[<>=~^]{0,3}v?[0-9]+(?:[.][0-9]+)+[a-z0-9.+-]*|[0-9.]+(?:ms|s|m|h|d|w|%)|<<.*|[a-z0-9_./@-]*/[a-z0-9_.@-]*[.][a-z]{1,5}")

_COUNT = re.compile("[0-9][0-9,.]{0,9}[km%]?")
_SENTENCE = re.compile("[ \t]*[A-Z][a-z]*[ \t]+[a-z]+[ \t]+[a-z]+")
_WHOLE = re.compile("([ \t]*" + _QUOTED + ")[ \t,;)}\\]]*")
_SQL = re.compile("insert[ \t\n]+into[^;]*|update[ \t\n]+[^;\n]{0,200}[ \t]set[ \t][^;\n]{0,300}|set[ \t]+password[^;\n]{0,200}")
_IDENTIFIED = re.compile("identified[ \t]+(?:with[ \t]+[^ \t\n]{1,60}[ \t]+)?(?:by|as)[ \t]+(?:password[ \t]+)?(" + _QUOTED + "|\\\\{0,8}'[^'\n]*'|[^ \t\n;]+)")
_LITERAL = re.compile("'(?:[^'\\\\\n]|\\\\[^'\n]|'')*'|\"[^\"\\\\\n]*\"")

# NAME VALUE with no sign between them: requirepass V, WITH PASSWORD 'V', ENV API_TOKEN V, the password is V.
_BESIDE = re.compile("(?:" + _STRONG + "[a-z0-9_.-]{0,40}|(?:^|[^a-z0-9.-])(?:auth|pwd|pass|pw))[\"'`]?((?:[ \t]+(?:is|was|as|to|set to|changed to|=>|->|==)[ \t]*:?)?)"
                     "(?:[ \t]*[(,][ \t]*|[ \t]+)(" + _VALUE + ")")
_BEFORE_WORD = re.compile("(?:unexpected|unknown|invalid|illegal|near|expected|stray|no such)[ \t\"'`]*(?:[a-z]+[ \t]+)?" + _END)
_LINE_OF_NAME = re.compile("[ \t]*(?:env|setenv|set|export|machine|set[ \t]+-[a-z]+)[ \t].*")

# The value stands in a place of its own: htpasswd -b FILE USER V, vault login V.
_PLACE = re.compile("(?:^|[^a-z0-9_-])(?:htpasswd[ \t]+(?:-[a-z0-9]+[ \t]+(?:[0-9]+[ \t]+)?){0,5}?-[a-z]{0,5}(?:n[a-z]{0,5}b|b[a-z]{0,5}n)[a-z]{0,5}[ \t]+(?:-[a-z0-9]+[ \t]+(?:[0-9]+[ \t]+)?){0,4}[^- \t\n][^ \t\n]*[ \t]+"
                    "|(?:htpasswd|mosquitto_passwd)[ \t]+(?:-[a-z0-9]+[ \t]+(?:[0-9]+[ \t]+)?){0,5}?-[a-z]{0,5}b[a-z]{0,5}[ \t]+(?:-[a-z0-9]+[ \t]+(?:[0-9]+[ \t]+)?){0,4}[^- \t\n][^ \t\n]*[ \t]+[^ \t\n]+[ \t]+"
                    "|vault[ \t]+login[ \t]+(?:--?[a-z][^ \t\n;|&]*[ \t]+){0,6}|vault[ \t]+operator[ \t]+unseal[ \t]+|rabbitmqctl[ \t]+(?:add_user|change_password)[ \t]+[^ \t\n]+[ \t]+"
                    "|net[ \t]+user[ \t]+[^ \t\n/]+[ \t]+|mc[ \t]+alias[ \t]+set[ \t]+[^ \t\n]+[ \t]+[^ \t\n]+[ \t]+[^ \t\n]+[ \t]+)([^- \t\n/|<>;&][^ \t\n]*)")
# user:password@host with no scheme in front, a Go data source name, and Oracle's user/password@db.
_SIGN_IN = re.compile("(?:^|[ \t\n\"'`=(,])([a-z0-9_.-]{1,64})([:/])([^ \t\n\"'`@/][^ \t\n\"'`@]{0,200})@([a-z(\\[0-9/]|" + _END + ")")
_ORACLE = re.compile("sqlplus|sqlldr|sqlcl|expdp|impdp|rman|oracle|userid|conn(?:ect)?[ \t]")
_NO_USER = ("npm", "file", "workspace", "git", "github", "mailto", "link", "portal", "patch", "http", "https", "ssh", "to", "from", "cc")
_PGPASS = re.compile("[ \t]*[^ \t\n:]{1,200}:(?:[0-9]{1,5}|[*]):[^ \t\n:]{1,100}:[^ \t\n:]{1,100}:([^ \t\n]+)[ \t]*")
_LONG_SIGN_IN = re.compile("://[^/ \t\n@:]{0,100}:([^/ \t\n@]+)@")
_HASH = re.compile("[$](?:apr1|argon2[a-z]{0,2}|2[abxy]|y|[156])([$][a-z0-9./$=,+*-]{8,})")   # of a password
_MARKER = re.compile("<(?:private key|secret|account|user|email) removed>")
_AWS_ROW = re.compile("(?:akia|asia)[a-z0-9]{12,}")
_LONG_WORD = re.compile("[A-Za-z0-9/+=]{12,}")
_KEY_END = re.compile("-----end [a-z0-9 ]{0,40}private key")
_KEY_LINE = re.compile("[ \t]*[a-z0-9+/=]{8,}[ \t]*")

_GLUED = re.compile("[ \t]-p([^ \t\n\"'`<]+)")   # mysql -pV, when a query before it is hard to read
_MYSQL = re.compile("(?:^|[^a-z0-9_])(?:mysql|mariadb)(?:-?(?:dump|admin|import|check|show|sh|pump|slap|binlog))?[ \t][^\n|;&]*" + _END)
# What is left of a value behind its marker: 'it'\''s', and a quoted value over two lines.
_REST = re.compile("<secret removed>(?:((?:\\\\{0,8}[\"']){1,6}[A-Za-z0-9!@#$%^&*+~?_-][^ \t\n,;)\\]}\"']*)|\n[ \t]*([^ \t\n\"'`=:,]{4,200})[\"'](?:[ \t\n]|" + _END + "))")
_BLANKS = re.compile("[^ \t\n]+")
_PORTS = re.compile("[0-9.:]*:[0-9:]*")
_WORD = re.compile("[^ \t\n\"'`,;(){}<>|=\\[\\]\\\\\u2502\u2551\u2192]+")
_RUNS = re.compile("[A-Z]?[a-z]+|[A-Z]+|[0-9]+")
_LOWER_CASE, _UPPER_CASE = re.compile("[a-z]"), re.compile("[A-Z]")
_JOINS = re.compile("[-_.]+")
NO_CALL = re.compile("[A-Za-z0-9]+(?:[(\\[{<][A-Za-z0-9!@#$%^&*~?+_-]+[)\\]}>])+[A-Za-z0-9!@#$%^&*~?+_-]+")   # Tiger(moon)45: right behind a call stands no word
_SIGN_WITHIN = re.compile("[A-Za-z0-9_.-]*[A-Za-z0-9][!@#$%^&*~+?]+[A-Za-z0-9][A-Za-z0-9_.-]*")   # p@ssword
PLAIN = "\ue001"   # in front of a hidden value that is a plain word: it is not hidden elsewhere, but named
# Twelve or more small words in a row, and none that every sentence has: the words that open a wallet.
_SMALL = "(?:^|[^a-z0-9_])([a-z]{3,8}(?:%s[a-z]{3,8}){11,})"
_PHRASE, _LISTED, _WORD_LIST = re.compile(_SMALL % " "), re.compile(_SMALL % "[ \t\n,.)\"'\u2502\u25510-9-]{1,60}"), re.compile(_SMALL % "(?:[ \t\n,;.()\"'`|\u2502\u2551\\[\\]\\\\#0-9-]|[0-9]:){1,60}")
_QUOTE = ("'", '"', "`")
_SMALL_WORD = re.compile("[a-z]+")
_NUMBER = re.compile("[0-9]")
_WORD_ON = re.compile("[a-z0-9_]")
_COMMON = set("the and for from are was not with has its but were been had his her our than".split())
_PHRASE_NAME = re.compile("mnemonic|(?:^|[^s])phrase|(?:seed|recovery|secret|12|24)[ _-]?words")
_WALLET = (12, 15, 18, 21, 24, 25)   # so many words has such a phrase
_SIGNED_BY = re.compile("(?:[:=][^a-z]*|\n[^a-z-]*[^a-z \t\n-][^a-z-]*)\\Z")   # NAME: V, or V on the next lines behind a sign or a number
_SPLIT = re.compile("[^/:]+")
_EVERYDAY = re.compile(
    "[0-9a-f]+[.]{2,3}[0-9a-f]+|[$%][{]?[A-Za-z_].*|--?[A-Za-z].*|[Vv]?[0-9]+(?:[.][0-9]+)+.*|[0-9]{4}-[0-9]{2}.*|[0-9.,]+[A-Za-z%]{0,4}|0[xX][0-9A-Fa-f]{1,15}|[0-9A-Fa-f]{1,15}"
    "|[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}|[a-z0-9-]+-[a-z0-9]{8,10}-[a-z0-9]{5}|[A-Za-z0-9_.@-]*[.][a-z]{1,5}[0-9]?"
    "|(?:sha|base|utf|oauth|aes|rsa|ed|ecdsa|x|md|http|ipv|python|node|win|arm|amd)[0-9]+[A-Za-z]*|[a-z]{2,}[0-9]{1,3}|[A-Z]{2,}[0-9]{1,6}|[0-9]{1,3}m[a-z-]+|[0-9a-f]{40}|[A-Za-z0-9_./-]+@[~^]?[0-9]+[.][0-9].*"
    "|[A-Za-z]*[A-Za-z][0-9]{1,2}(?:[A-Z][a-z]{2,})+[0-9]{0,2}|[a-z]+(?:[A-Z][a-z]+)+[0-9]{1,2}|[A-Za-z_][A-Za-z0-9_]{0,24}(?:[.][A-Za-z_][A-Za-z0-9_]{0,24}){2,}")
_NAME_PART = re.compile("[A-Za-z]+[0-9]{1,3}")   # of a longer name, Login_WithToken_Returns401
_NO_ANSWER = re.compile("[\\[{(<#/.~].*|.*[:,;{(\\[]|[vV]?[0-9]+(?:[.][0-9]+)+|[0-9]{4}-[0-9]{2}.*|[A-Za-z0-9_./@-]*(?:/|[.][a-z]{1,5}[0-9]?)[A-Za-z0-9_-]*")
_ALGORITHM = re.compile("h1|(?:sha|md|blake)[0-9a-z]{1,4}")
# The number of a run or a commit is no secret, though it looks like one.
_NO_VALUE = re.compile("[$%-].*|[Vv]?[0-9]+(?:[.][0-9]+)+.*|[0-9]{4}-[0-9]{2}.*|[0-9.,]+[A-Za-z%]{0,4}|[A-Za-z0-9_.@-]*[.][a-z]{1,5}[0-9]?|[A-Za-z]*[A-Za-z][0-9]{1,2}(?:[A-Z][a-z]{2,})+[0-9]{0,2}")
_ID_BEFORE = re.compile("(?:^|[^a-z])(?:trace|span|request|req|event|correlation|commit|run|job|build|message|digest)(?:[ _-]?id)?[\"']?[:= ]{1,3}[\"']?" + _END)
_PREFIXED = re.compile("(?:[A-Za-z][A-Za-z0-9]{1,11}[_-](?:[a-z]{2,4}_)?|SK|v1[.]0-)[0-9a-f]{32,}(?:_[0-9a-f]+)?")
_DIGEST = re.compile("(?:sha|md|blake|commit|rev|tree|image|layer)[0-9a-z]*[_-].*")


def lower(text):
    return text.translate(_LOWER)


def _runs(word):
    """(letters and digits both, how many characters of them, in how many runs)"""
    runs = _RUNS.findall(word)
    digits = sum(r[0] <= "9" for r in runs)
    return 0 < digits < len(runs), sum(map(len, runs)), len(runs)


def random_word(word):
    """Random on its face: hidden with no name near it."""
    if len(word) < 12 or _DIGEST.fullmatch(lower(word)):
        return False
    if _PREFIXED.fullmatch(word):
        return True
    mixed, size, runs = _runs(word)
    if not mixed or _EVERYDAY.fullmatch(word) or not _LOWER_CASE.search(word) or not _UPPER_CASE.search(word):
        return False
    return size * 10 <= runs * 17 or (size >= 20 and runs > 5 and size * 10 <= runs * 27 and any(len(p) >= 16 for p in _JOINS.split(word)))


def looks_secret(word):
    """Looks like a secret beside a name for one: letters and digits mixed, and no version, file name, date,
    unit, id, or everyday word with a number."""
    word = word.strip(".!?*~")
    if len(word) < 8 or _EVERYDAY.fullmatch(word):
        return False
    mixed, size, runs = _runs(word)
    if not mixed:
        return False
    parts = _JOINS.split(word)
    return any(c in "!@#$%^&*~+?" for c in word) or (size >= 10 and size * 10 <= runs * 17) or any(
        len(p) >= 8 and _runs(p)[0] and not _EVERYDAY.fullmatch(p) and not (len(parts) > 2 and _NAME_PART.fullmatch(p)) for p in parts)


def _ruled(line):
    return bool(_RULE.fullmatch(line)) and bool(_RULED.search(line))


def lines_alone(text):
    """The text without what a tool puts in front of its lines, at the same length."""
    return _no_prefixes(text).replace("\u2192", " ")


def names_secret(command):
    return bool(_SHOWS.search(lower(command)))


def _as_blanks(match):
    return " " * len(match.group())


def _no_prefixes(text):
    """The text with what a tool puts in front of its lines blanked, at the same length."""
    def blank(match):
        prefix = match.group(2)
        return match.group(1) + (" " * (len(prefix) - 1) + "\u2192" if prefix[-1] == "\u2192" else " " * len(prefix))
    text = _REMOVED.sub("\\1 ", text) if _DIFF.search(text) else _REMOVED_ALONE.sub("\\1 \\2", text)
    return _PREFIX.sub(blank, text)


def _view(text):
    return _WRITTEN.sub(_as_blanks, _no_prefixes(text))


def _indent(line):
    return len(line) - len(line.lstrip(" \t\u2192"))


def _cells(line):
    """[(start, end)] of the cells of a table row, trimmed, and how they are parted."""
    for parted in (_BARS, _COMMA, _WIDE):
        cells, at = [], 0
        for match in parted.finditer(line):
            cells.append((at, match.start()))
            at = match.end()
        cells.append((at, len(line)))
        if parted is _BARS or parted is _WIDE:
            cells = [(a, b) for a, b in cells if line[a:b].strip(" \t")]
        if len(cells) > 1:
            return cells, parted
    return [], None


def _only_name(text):
    """A cell or line that is a name for a secret and nothing else."""
    if not _NAME_ALONE.fullmatch(text) or not _NAME.search(text):
        return False
    text = text.strip(" \t\"'`*:=")   # "API token", not "Token refresh"
    return " " not in text or bool(_NAME_LAST.search(text[text.rfind(" ") + 1:]))


def _odd(word):
    """Not an everyday word: it has a digit or a sign in it."""
    return len(word) >= 5 and any(c in "0123456789!@#$%^&*~+?" for c in word[1:]) and not word.startswith(("$", "-", "/", ".", "~/", "http", "@"))


class _Reader:
    def __init__(self, text):
        self.text, self.view = text, _view(text)
        self.low = lower(self.view)
        self.lines, at = [], 0
        for line in self.low.split("\n"):
            self.lines.append((at, at + len(line)))
            at += len(line) + 1
        self.spans = []

    def add(self, start, end):
        inner = _INNER.search(self.low[start:end + 8])
        if inner:   # a=b&password=V: the next name has a value of its own
            end = min(end, start + inner.start())
        while start < end and self.low[start] in " \t\n":
            start += 1
        while end > start and self.low[end - 1] in " \t\n,;":
            end -= 1
        if start < end:
            self.spans.append((start, end))

    def line(self, i):
        return self.low[self.lines[i][0]:self.lines[i][1]]

    def value_fields(self):
        """"name": "DB_PASSWORD", "value": V, in one order or the other, or "db_password": { ... "value": V."""
        for match in _VALUE_FIELD.finditer(self.low):
            start, end = match.span(2)
            if _PLAIN.fullmatch(match.group(2)) or (match.group(1) == "default" and _COUNT.fullmatch(match.group(2))):
                continue
            begin = self.low.rfind("\n", 0, match.end(1)) + 1
            if self.low[start] not in "\"'`\\" and not self.low[begin:match.start(1)].strip(" \t-\u2192"):
                stop = self.low.find("\n", end)
                end = len(self.low) if stop < 0 else stop   # a YAML value goes to the end of its line
            if match.group(1).startswith("secret") or self.named_field(match.start(1), end):
                self.add(start, end)

    def named_field(self, at, end):
        start = max(0, at - 600)
        before = self.low[start:at]
        gap = None
        for gap in _BLANK_LINE.finditer(before):
            pass
        if gap:
            start += gap.end()
            before = self.low[start:at]
        named = None
        for named in _NAME_FIELD.finditer(before):
            pass
        if named and before.count("\n", named.end()) <= 8:
            name = before[named.end():]
            return bool(_NAME.search(name) or _CAMEL_KEY.search(self.view[start + named.end():at]) or _KEY_1.match(name))
        after = self.low[end:end + 200]
        stop = _NEXT_ENTRY.search(after)
        after = after[:stop.start()] if stop else after
        field = _NAME_FIELD.search(after)
        if field and _NAME.search(after[field.end():]):
            return True
        parent = before[before.rfind("}") + 1:]
        return parent.count("\n") <= 8 and bool(_NAME.search(parent))

    def entry(self, i):
        """The value of a line under a name: of "key: value" the value, else the line."""
        at = self.lines[i][0]
        match = _ENTRY.fullmatch(self.line(i))
        if not (match.group(2) and _ABOUT.fullmatch(match.group(2))) and not _PLAIN.fullmatch(match.group(3)):
            self.add(at + match.start(3), at + match.end(3))

    def blocks(self):
        """password: |, tokens: [, credentials: and the lines under it."""
        done = 0
        for i in range(len(self.lines)):
            line = self.line(i)
            match = _BLOCK.fullmatch(line) if i >= done and len(line) < 300 else None
            if not match or _STATEMENT.match(line):
                continue
            base, opener = len(match.group(1)), match.group(4)
            for j in range(i + 1, len(self.lines)):
                below, done = self.line(j), j
                word = below.strip(" \t\u2192")
                if opener:
                    if word[:1] in (")", "]", "}"):
                        break
                    self.entry(j)
                elif word and _indent(below) <= base and not (word.startswith("- ") and _indent(below) == base and not match.group(2)):
                    break
                elif match.group(3):
                    self.add(*self.lines[j])
                else:
                    self.entry(j)

    def secret_kind(self):
        """Kubernetes: everything under data of a kind: Secret, in the same document."""
        if not _SECRET_KIND.search(self.low):
            return
        secret, stop = False, 0
        for i in range(len(self.lines)):
            if i == stop:
                stop += 1
                while stop < len(self.lines) and not self.line(stop).startswith("---"):
                    stop += 1
                secret = bool(_SECRET_KIND.search(self.low, self.lines[i][0], self.lines[stop - 1][1]))
            match = _DATA.fullmatch(self.line(i)) if secret else None
            for j in range(i + 1, len(self.lines)) if match else ():
                below = self.line(j)
                if _indent(below) <= len(match.group(1)) and below.strip(" \t\u2192"):
                    break
                field = _FIELD.search(below)
                if field:
                    self.add(self.lines[j][0] + field.start(1), self.lines[j][0] + field.end(1))
                elif not below.rstrip(" \t").endswith((":", "|", ">", "{")):
                    self.add(*self.lines[j])
        for data in _DATA_INLINE.finditer(self.low):
            for field in _FIELD.finditer(data.group(1)):
                self.add(data.start(1) + field.start(1), data.start(1) + field.end(1))

    def elements(self):
        """<password>V</password>, <key>ApiToken</key><string>V</string>."""
        for match in _ELEMENT.finditer(self.low):
            tag, content = match.groups()
            if _NAME.search(tag) and not _ORDINARY.fullmatch(content) and (" " not in content.strip(" \t\n") or "=" not in tag):
                self.add(match.start(2), match.end(2))
            elif _only_name(content) or _CAMEL_KEY.search(self.view[match.start(2):match.end(2)]):
                following = _NEXT_ELEMENT.match(self.low, match.end(2))
                if following:
                    self.add(following.start(1), following.end(1))

    def tables(self):
        """A column under the name of a secret, and NAME | V in one row."""
        done = 0
        for i, (at, end) in enumerate(self.lines):
            line = self.line(i)
            if end - at > 2000 or not _NAME.search(line):
                continue
            cells, parted = _cells(line)
            named = [k for k, (a, b) in enumerate(cells) if _only_name(line[a:b])]
            if not named:
                continue
            j = i + 1
            ruled = j < len(self.lines) and _ruled(self.line(j))
            j += 1 if ruled else 0
            header = ruled or (i >= done and (i == 0 or _cells(self.line(i - 1))[1] is not parted) and all(_HEADING.fullmatch(line[a:b]) and not _odd(line[a:b].strip(" \t\"")) for a, b in cells) and not (parted is _COMMA and ", " in line))
            rows = 0
            for j in range(j, len(self.lines)) if header else ():
                row = self.line(j)
                if rows == 0 and _ruled(row):
                    continue
                below, how = _cells(row)
                if how is not parted or (parted is not _WIDE and len(below) != len(cells)):
                    break
                rows, done = rows + 1, j
                for k in named:
                    if parted is not _WIDE or len(below) == len(cells):
                        a, b = below[k]
                        self.cell(j, a, b, line[slice(*cells[k])])
                    else:   # an empty cell: go by where the column stands
                        for a, b in below:
                            if cells[k][0] <= a < (cells[k + 1][0] if k + 1 < len(cells) else a + 1):
                                self.cell(j, a, b, line[slice(*cells[k])])
            if parted is not _COMMA and (not rows or (len(cells) == 2 and not ruled)):
                for k in named:
                    # a shell pipe is no row: cat token.txt | wc -c
                    row = parted is _BARS and (line.lstrip(" \t").startswith(("|", "\u2502", "\u2551")) or " " not in line[:cells[k][1]].strip(" \t")) and (k == 0 or len(cells) == 2)
                    if k + 1 < len(cells) and (row or len(cells) == 2 and parted is _WIDE) and not _only_name(line[slice(*cells[k + 1])]):
                        value = line[slice(*cells[k + 1])].strip(" \t")
                        if parted is not _WIDE or " " not in value or not line.strip(" \t").startswith("-"):   # not the help text of an option
                            self.cell(i, *cells[k + 1], line[slice(*cells[k])])

    def cell(self, i, start, end, name=""):
        text = self.line(i)[start:end].strip(" \t\"'`")
        at = self.lines[i][0]
        if ("token" in name and _COUNT.fullmatch(text)) or _SENTENCE.match(self.view[at + start:at + end]):
            return   # how many tokens a call used, or what a name means
        if not _DATE.fullmatch(text) and not _PLAIN.fullmatch(text) and not _ORDINARY.fullmatch(text):
            self.add(self.lines[i][0] + start, self.lines[i][0] + end)

    def next_lines(self):
        """The name on a line of its own, or in a sentence that ends in ":", and the value on the next line."""
        for i in range(len(self.lines) - 1):
            line = self.line(i).rstrip(" \t")
            if len(line) > 300 or not _NAME.search(line):
                continue
            opens = line.endswith((":", "=", "?"))
            if not opens and not _only_name(line):
                continue
            j = i + 1
            while j < min(i + 4, len(self.lines)) and (not self.line(j).strip(" \t") or _ruled(self.line(j))):
                j += 1
            if j < len(self.lines):
                word = self.line(j).strip(" \t")
                if word and " " not in word and "\t" not in word and not _ORDINARY.fullmatch(word) and word.strip("`*-_=.#>~") == word and not word.endswith((":", "{", "[", "(", ",")) and (opens or _odd(word) or word[0] in "\"'"):
                    whole = _WHOLE.fullmatch(self.line(j))
                    self.add(self.lines[j][0], self.lines[j][0] + (whole.end(1) if whole else len(self.line(j))))

    def signed(self):
        for match in _SIGNED.finditer(self.low):
            start, end = match.span(2)
            bare = match.group(2).strip("\\\"'`.!?:*")
            called = _BLANKS.match(self.low, start).group() if self.low[end:end + 1] == "(" else ""
            if called and (NO_CALL.fullmatch(called) or " key" in match.group()):   # Secret Key: Tiger(moon)45
                end, called = start + len(called), ""
            if bare and bare[0] not in "-$/." and not _PLAIN.fullmatch(bare) and not _ORDINARY.fullmatch(bare) and not called and not _IN_ADDRESS.search(self.low[max(0, match.start() - 60):start]) and (match.group(1) or (_odd(bare) and not _OTHER_KEY.search(self.low, max(0, match.start() - 12), start))):
                self.add(start, end)
        for match in _CAMEL_SIGNED.finditer(self.view):
            if _odd(lower(match.group(1)).strip("\"'`\\")) and not _OTHER_KEY.search(self.low, max(0, match.start() - 12), match.start(1)):
                self.add(*match.span(1))
        for match in _DECLARED.finditer(self.low):
            if match.group(1)[1:2] != "$":
                self.add(*match.span(1))
        for match in _LAST.finditer(self.low):
            bare = match.group(2).strip("\\\"'`.!?:*")
            if bare and bare[0] not in "-$" and not _PLAIN.fullmatch(bare) and not _ORDINARY.fullmatch(bare) and (_odd(bare) or match.group(1).startswith("pass")):
                self.add(*match.span(2))
        for match in _FIRST.finditer(self.low):
            start = max(0, match.start() - 200)
            before = _WORD_BEFORE.search(self.low[start:match.start()])
            if before and _odd(before.group().strip("\"'` \t")):
                self.add(start + before.start(), start + before.end())
        for match in _SENT.finditer(self.low):
            if match.group(1)[0] != "$" and match.group(1)[:2] != "\"$" and (_NAME.search(match.group(2)) or _HASHES.search(match.group(2))):
                self.add(*match.span(1))
        for match in _ANSWERED.finditer(self.low):
            self.add(*match.span(1 if match.group(1) else 2))
        for match in _TYPED.finditer(self.low):
            if _NAME.search(self.low, max(self.low.rfind("\n", 0, match.start()) + 1, match.start() - 200), match.start()):
                self.add(*match.span(1))

    def statements(self):
        for match in _IDENTIFIED.finditer(self.low):
            self.add(*match.span(1))
        for match in _SQL.finditer(self.low):
            if _NAME.search(match.group()):
                for literal in _LITERAL.finditer(match.group()):
                    self.add(match.start() + literal.start(), match.start() + literal.end())

    def places(self):
        for match in _FLAG_NEXT.finditer(self.low):
            self.add(*match.span(1 if match.group(1) else 2))
        for match in _PLACE.finditer(self.low):
            self.add(*match.span(1))
        for match in _SIGN_IN.finditer(self.low):
            user, sign, value, host = match.groups()
            if sign == "/":
                if not _ORACLE.search(self.low, max(self.low.rfind("\n", 0, match.start()) + 1, match.start() - 200), match.start(1)):
                    continue
            elif user in _NO_USER or value.startswith("sha256") or (host in "0123456789" and not _odd(value)) or not host:
                continue
            self.add(*match.span(3))
        for pattern in (_LONG_SIGN_IN, _HASH):
            for match in pattern.finditer(self.low):
                self.add(*match.span(1))
        for i, (at, end) in enumerate(self.lines):
            line = self.line(i)
            match = _PGPASS.fullmatch(lower(self.text[at:end]))
            if match:
                self.add(at + match.start(1), at + match.end(1))
            row = _AWS_ROW.search(line) if "\t" in line else None
            if row:
                for word in _LONG_WORD.finditer(self.view[at:end], row.end()):
                    self.add(at + word.start(), at + word.end())
            if "-----end" in line and _KEY_END.search(line) and "-----begin" not in self.low[:at]:
                j = i
                while j > 0 and _KEY_LINE.fullmatch(self.line(j - 1)):
                    j -= 1
                self.add(self.lines[j][0], at)


def phrases(text):
    """(spans of the word lists that open a wallet, all rows that can be one: what stands of them is named)"""
    low, spans, runs, taken = lower(_WRITTEN.sub(_as_blanks, text)), [], [], []
    for pattern in (_PHRASE, _WORD_LIST, _LISTED):   # on one line; in any other form behind its name; a list of words
        for match in pattern.finditer(low):
            rows = [[]]
            for word in _SMALL_WORD.finditer(low, *match.span(1)):
                if word.group() in _COMMON or _WORD_ON.match(low, word.end()):   # the first letters of a longer one
                    rows.append([])
                else:
                    rows[-1].append(word)
            for row in rows:
                if len(row) < 12 or any(a < row[-1].end() and row[0].start() < b for a, b in (taken if pattern is _WORD_LIST else taken + spans)):
                    continue
                start, end = row[0].start(), row[-1].end()
                named = [max(0, start - 200) + m.end() for m in _PHRASE_NAME.finditer(low[max(0, start - 200):row[3].end()])]
                if named:   # the name can be a part of the row
                    row = row[next((i for i, word in enumerate(row[:-11]) if word.start() >= named[-1]), 0):]
                    blank = next((i for i in range(1, len(row)) if "\n\n" in low[row[i - 1].end():row[i].start()]), 0)
                    if blank in _WALLET:   # the phrase ends at the first blank line
                        row = row[:blank]
                    if pattern is _WORD_LIST and _SIGNED_BY.search(low, named[-1], row[0].start()) and (   # behind it more can follow
                            not _NUMBER.search(low, named[-1], row[0].start()) or _NUMBER.search(low, row[0].end(), row[1].start())):   # not "1. Check that every word"
                        row = row[:max(n for n in _WALLET if n <= len(row))]
                    start, end = row[0].start(), row[-1].end()
                hide = named and len(row) in _WALLET or pattern is _PHRASE and text[start:end] == low[start:end] and len(row) in _WALLET and low[max(0, start - 1):start] in _QUOTE and low[end:end + 1] in _QUOTE
                if hide:
                    spans.append((start, end))
                elif named or pattern is not _WORD_LIST:
                    taken.append((start, end))
                else:
                    continue
                runs.append(PLAIN + text[start:end])
    return spans, runs


def structures(text):
    """Spans of the values that the layout ties to a name."""
    reader = _Reader(text)
    for read in (reader.value_fields, reader.blocks, reader.secret_kind, reader.elements, reader.tables, reader.next_lines, reader.signed, reader.statements, reader.places):
        read()
    return reader.spans


def _words(text, start, end, near, spans):
    for match in _WORD.finditer(text, start, end):
        at, word = match.start(), match.group()
        if len(word) < 8:
            continue
        slashes = word.count("/")
        path = slashes > 1 or word[0] in "/.~" or (slashes and "." in word)
        plain = word.replace("/", "").replace("+", "").rstrip("=") if slashes and len(word) >= 24 else ""
        if plain and _LONG_WORD.fullmatch(word) and (random_word(plain) or near and _shuffled(plain)):
            spans.append((at, at + len(word)))
            continue
        before = ""
        for piece in _SPLIT.finditer(word):
            digest, before = _ALGORITHM.fullmatch(lower(before)), piece.group()
            if digest:
                break   # go.sum and image digests: h1:..., sha256:...
            if random_word(piece.group()) or (near and not path and looks_secret(piece.group()) and not _ID_BEFORE.search(lower(text[max(0, at - 30):at]))):
                spans.append((at + piece.start(), at + piece.end()))


def nearby(text, named):
    """Spans of the words that look like a secret: near a name for one, all over the text when the command named
    one, and anywhere when they are random on their face."""
    low, spans, near = lower(_WRITTEN.sub(_as_blanks, _MARKER.sub(lambda m: "<" * len(m.group()), text))), [], []
    if named:
        near.append((0, len(text)))
        # The first line, when it is one word: what `cat token.txt` or `echo $DB_PASSWORD` prints, whatever it looks like.
        start = len(text) - len(text.lstrip(" \t\n"))
        end = text.find("\n", start)
        alone = text[start:len(text) if end < 0 else end].strip(" \t")
        if len(alone) > 3 and not any(c in alone for c in " \t") and not _ORDINARY.fullmatch(lower(alone)) and not _NO_ANSWER.fullmatch(alone):
            spans.append((start, start + len(alone)))
    else:
        starts = sorted([m.start() for m in _NEAR.finditer(low)] + [m.start() for m in _CAMEL_KEY.finditer(text)])
        last = 0
        for at in starts:
            start = max(last, low.rfind("\n", max(0, at - 100), at) + 1, at - 100)
            end = low.find("\n", at + 1)
            end = len(low) if end < 0 else end
            if end < at + 300:   # and the next line that is not blank
                while end < len(low) and low[end] in " \t\n":
                    end += 1
                stop = low.find("\n", end)
                end = min(len(low) if stop < 0 else stop, end + 300)
            else:
                end = at + 300
            if end > last:
                near.append((start, end))
                last = end
    last = 0
    for start, end in near:
        _words(text, last, start, False, spans)
        _words(text, start, end, True, spans)
        last = end
    _words(text, last, len(text), False, spans)
    for match in _BESIDE.finditer(low):
        value, start = match.group(2), match.start(2)
        bare = value.strip("\\\"'`.!?:*")
        quoted, linked = bare != value and value[0] in "\"'`\\", match.group(1)
        passes = match.group().lstrip("\n \t\"'(,").startswith(("passw", "passphrase", "requirepass", "masterauth"))
        begin = low.rfind("\n", 0, start) + 1
        stop = low.find("\n", start)
        rest = low[match.end():len(low) if stop < 0 else stop].strip(" \t.!;\"'")
        if not bare or (bare[0] in "-$" and not (value[0] == "'" and stands_alone(text[start + 1:match.end() - 1], True))) or _PLAIN.fullmatch(bare) or _ORDINARY.fullmatch(bare) or _DATE.fullmatch(bare) or ("tokens" in match.group() and _COUNT.fullmatch(bare)) or _BEFORE_WORD.search(low[max(begin, match.start() - 30):match.start()]):
            continue
        if _odd(bare) or (passes and quoted) or ((not rest or low[match.end():match.end() + 1] in (",", ".")) and passes and (linked or len(_BLANKS.findall(low[begin:start])) < 3)) or (
                not rest and _LINE_OF_NAME.fullmatch(low[begin:start])):
            spans.append((start, match.end()))
    for match in _REST.finditer(text):
        spans.append(match.span(1) if match.group(1) else match.span(2))
    for match in _GLUED.finditer(low):
        start = match.start()
        if not match.group(1).startswith(("$", "ort")) and not _PORTS.fullmatch(match.group(1)) and _MYSQL.search(low[max(0, start - 400):start + 1]):
            spans.append(match.span(1))
    return spans


# The value that starts at a place, read as a whole: what a pattern takes there can end at a sign in the middle of it.
_LEADS = re.compile("(?:[ \t]|\\\\?\n|[|>][-+0-9]{0,2}[ \t]*\n)*(?:(?:[$]|[bfruBFRU]{1,2})\\\\{0,8}[\"']|[*]{2}[ \t]*[\"'`])?")
_INNER_QUOTE = re.compile("'\\\\{1,8}''|'\\\\{0,8}\"'\\\\{0,8}\"'")   # a quote inside a string of the shell: '\\'' and '"'"'
_OPENS = re.compile("\\\\{0,8}[\"']|`")
_ESCAPED = re.compile("\\\\(?:u00([2-7][0-9A-Fa-f])|([^\n]))")
_PERCENT = re.compile("%([2-7][0-9A-Fa-f])")
_IN_URL = re.compile("://[^/ \t\n@:]{0,100}:([^ \t\n]{1,300})@")
_ADDRESS_USER = re.compile("://(?:[^/ \t\n@:]{0,100}:)?\\Z")
_ANY_QUOTE = re.compile("\\\\*[\"'`]")
_APOSTROPHE = re.compile("[a-z]'[a-z]")
_BEHIND = re.compile("(?:</[A-Za-z].*|\\][(].*|@(?:(?:tcp|unix)[(].*|//.*|[a-z][a-z0-9.-]*(?:[:/?].*)?)|(?:[|;]|&&)[a-z]{2,12})$")
_HOST_PORT = re.compile("[0-9]{1,5}/")
_USER_PART = re.compile("[A-Za-z0-9_.@+-]{1,64}:")
_SCHEME = re.compile("(?:bearer|basic|token|apikey|digest)[ \t]+")
_TO_A_QUOTE = re.compile("[^\"']*[^\"'\\\\]")
_TO_AN_END = re.compile("[^;|&<>]+")
_FEWEST, _MOST = 6, 300   # characters of a value that is hidden wherever it stands
_SIGNS = "!#$%^&*~+?=@;|\\<>()[]{}`\"'"
# With signs in it, and still no secret: $NAME, -flag=x, f(x), Vec<u8>, a[0].b, name=, x1.config, a path.
_NO_SECRET = re.compile("[$%][{]?[A-Za-z_][A-Za-z0-9_.]*[}]?%?(?:/.*)?|[$%]?[({].*[)}]|--?[A-Za-z][a-z-]*(?:=.*)?|[A-Za-z_.]+[0-9]?(?:[(][A-Za-z0-9_.,=/\"' -]*[),(]|(?:<[A-Za-z0-9_.,|*&\"' -]*>|\\[[A-Za-z0-9_.,|*&\"' -]*\\])+[A-Za-z0-9_.?]*)|[^@]+@[A-Za-z0-9.-]+[.][a-z]{2,}"
                        "|[0-9.,:]+[A-Za-z%]{0,4}|[A-Za-z0-9_-]+[.][a-z]{2,10}|-[0-9a-f]+(?:\\\\?[.][a-z]+)?|[A-Za-z]:\\\\.*|(?:/[a-z0-9_.-]+){2,}/?|(?:[A-Za-z0-9_-]+/)+[A-Za-z0-9_-]+[.][a-z]{2,5}(?::[0-9]+)*")
_HOST_AND_PORT = re.compile("[a-z0-9_./-]+:[0-9]{1,5}(?:/.*)?")
_FIRST_PART = re.compile("[^,;|&<>()\\[\\]{}\"'`\\\\\u2192]+")
_EDGES = ".,:;!?*~()[]{}<>\"'`"
_AN_ADDRESS = re.compile("[A-Za-z]:\\\\|[^:]*:(?://|[0-9]{1,5}(?:/|\\Z))")   # C:\\x, https://x, host:80/x
_CALL = re.compile("[*&]*([A-Za-z_][A-Za-z0-9_.]*)[(\\[{]")
GROUPED = "\ue004"   # a blank inside a key that is written in groups: while the rules run, the key is one word
# These match every word, so that a long one is read once.
_ROW, _GROUP, _KEY_ROW = re.compile("[A-Za-z0-9]+(?: {1,2}[A-Za-z0-9]+)*"), re.compile("[A-Za-z0-9]+"), re.compile("[A-Za-z0-9]+(?:\ue004+[A-Za-z0-9]+)*")
_COUNTED = re.compile("[A-Za-z]*[0-9]+|[0-9]+[A-Za-z]+")
_RUNS_ON = re.compile("[^ \t\n\"'`<>|,;.)\\]}\\\\]|[.,;)\\]}][A-Za-z0-9]")
_NOT_HEX, _VALUE_HERE = re.compile("[G-Zg-z]"), re.compile("[:=][ \t*]*[\"'`]?\\Z")
# What stands behind a hidden value up to the end of its line: "Secret key: <secret removed> EFGH".
_LEFT_BEHIND = re.compile("(?::|[ \t]=)[ \t*]*<secret removed>[ \t]+([A-Za-z0-9+/=_-]+(?:[ \t]+[A-Za-z0-9+/=_-]+){0,11})[.]?[ \t]*(?:[\n,;(]|\\Z)")
_BETWEEN = "(?:[ \t]*[,|+\u00b7\u2022][ \t]*[\"'`]?|[\"'`]?[ \t]*[,|+\u00b7\u2022]?[ \t]*[\"'`]|[ \t]{1,2})"
_GROUPS_BEHIND = re.compile("<secret removed>(?:[ \t]*\n)?" + _BETWEEN + "([A-Za-z0-9]{2,12}(?:" + _BETWEEN + "[A-Za-z0-9]{2,12})*)(?:[^A-Za-z0-9_./:=-]|\\Z)")   # or in front of another word
# A word of a hidden value, whatever stands before it, but no $NAME and no host behind @; the n of V\\nV is a line end.
_WIDE_SIGN = "\x80-\xbf\xd7\xf7\u2000-\u2bff\u3000-\u3004\u3008-\u3020\ue000-\uf8ff\ufe30-\ufe4f\ufeff-\uff0f\uff1a-\uff20\uff3b-\uff40\uff5b-\uff65\ufffd\U0001f000-\U0001ffff"   # “ … → ✔
_IN_VALUE = re.compile("(?:^_{0,2}|[=/:][ \t]*[\"'`*_-]{0,3}|\\\\{1,8}[nrt]|[^A-Za-z0-9_.@$\x80-\U0010ffff-][-_]{0,2})((?:[A-Za-z0-9]|[^\x00-\x7f])(?:[A-Za-z0-9_.-]|[^\x00-\x7f])*)")
_WIDE_SIGNS, _WIDE_ENDS = re.compile("[" + _WIDE_SIGN + "]+"), re.compile("^[" + _WIDE_SIGN + "]+|[_.-]*[" + _WIDE_SIGN + "]*\\Z")
_COLOR_WRITTEN = re.compile("(?:\\\\{1,4}(?:u001[bB]|x1[bB]|033|e)|\\^\\[)\\[[0-9;]*m")   # as a JSON log writes it
_NAME_INSIDE = re.compile("[a-z0-9_-]{0,20}(?:" + _STRONG + "|[^a-z](?:key|" + _SHORT + "))[a-z0-9_-]{0,20}[^a-z0-9\n\ue000-\ue004]{0,4}[:= ]")
_LONGEST_VALUE = 5000
_USER_FIRST = re.compile("(?:[^A-Za-z0-9 \t\n]+[ \t]+)?[\"']?[^ \t\n\"':/]+[\"']? ?[:/]")
_NO_VALUE_NEXT = re.compile("[(]|\\\\{0,8}[\"']?[ \t]*[:=]")   # it is a name, a call or a file
_WORDISH, _ONLY_DIGITS = re.compile("[A-Za-z]?[a-z]*(?:[A-Z][a-z]+)*"), re.compile("[0-9]+")
_WORDS = re.compile("[A-Za-z0-9]+(?: {1,2}[A-Za-z0-9]+){1,7}")
_BASE64 = re.compile("[A-Za-z0-9+/]{6,}={0,2}")
_ONLY_JOINS = re.compile("[A-Za-z0-9_./:,@-]+")
_LETTER, _ANY_MARK = re.compile("[A-Za-z]|[^\x00-\x7f]"), re.compile("[\ue000-\ue004]|removed>|://")


def _shuffled(word):
    """Upper and lower case change as in no name: aX3.kQ9, not a file, a class or a variable."""
    mixed, size, runs = _runs(word)
    return bool(_LOWER_CASE.search(word) and _UPPER_CASE.search(word)) and len(word) >= (8 if mixed else 12) and size * 10 <= runs * (29 if mixed else 30)


def _string_at(text, at):
    """What stands between the quotes that open at `at`, on one line, or "" when they stay open."""
    stop = text.find("\n", at)
    stop = min(len(text) if stop < 0 else stop, at + _MOST + 40)
    inner = _INNER_QUOTE.match(text, at)
    if inner:
        sign, start, out = inner.group(), inner.end(), ""
        while True:
            end = text.find(sign, start, stop)
            if end < 0:
                return ""
            out += text[start:end]
            start = end + len(sign)
            again = next((s for s in (f'"{sign}"{sign}', "\\" + sign * 2) if text.startswith(s, start)), None)
            if not again:
                return out
            out, start = out + "'", start + len(again)   # a quote in a string inside a string
    opens = _OPENS.match(text, at)
    if not opens:
        return ""
    slashes, quote, out, start = len(opens.group()) - 1, opens.group()[-1], "", opens.end()
    end = start - 1
    while True:
        end = text.find(quote, end + 1, stop)
        if end < 0:
            return ""
        inner = _INNER_QUOTE.match(text, end) if quote == "'" and not slashes else None
        if inner:   # 'it'\\''s'
            out, start, end = out + text[start:end] + "'", inner.end(), inner.end() - 1
            continue
        if quote == "'" and not slashes and text[end + 1:end + 2] == "'":   # 'it''s' in YAML and SQL
            out, start, end = out + text[start:end] + "'", end + 2, end + 1
            continue
        inner = _INNER_QUOTE.match(text, end - 1) if quote == '"' and not slashes and end > start else None
        if inner:   # "it's" in a string of the shell
            out, start, end = out + text[start:end - 1] + "'", inner.end(), inner.end() - 1
            continue
        first = end
        while first > start and text[first - 1] == "\\":
            first -= 1
        if quote == "`" or (quote == "'" and not slashes) or (end - first) % (2 * slashes + 2) == slashes:
            return out + text[start:end - slashes]


def _unescaped(text):
    return _ESCAPED.sub(lambda m: chr(int(m.group(1), 16)) if m.group(1) else m.group(2), text)


def stands_alone(word, quoted):
    """A secret by its own look, so that hiding it wherever it stands takes no everyday word with it."""
    if not _FEWEST <= len(word) <= _MOST or "://" in word or (word[:2] == "//" and "@" in word) or any(c in word for c in "\n\ue000\ue001\ue002\ue003\ue004") or _MARKER.search(word):
        return False
    if " " in word or "\t" in word:
        return quoted and any("/" not in part and stands_alone(part, True) for part in _BLANKS.findall(word))
    core = word.strip(_EDGES)
    if _shuffled(core) and core[1:3] != ":\\":   # C:\\ begins a path
        return True
    if len(core) < 4 or _NO_SECRET.fullmatch(core) or _NO_SECRET.fullmatch(word) or (not quoted and _HOST_AND_PORT.fullmatch(core)):
        return False
    if NO_CALL.fullmatch(core) or _SIGN_WITHIN.fullmatch(core):
        return True
    call = None if quoted else _CALL.match(core)
    if call and (len(call.group(1)) >= 8 or not _runs(call.group(1))[0]):
        return False
    letters = _LOWER_CASE.search(core) or _UPPER_CASE.search(core)
    digits = any("0" <= c <= "9" for c in core)
    if _ONLY_JOINS.fullmatch(core):
        plain = core.replace("/", "")
        return bool(letters and digits) and (random_word(plain) or _shuffled(plain) or not _NO_VALUE.fullmatch(core.lstrip("-")))
    if letters and digits:
        return not _NO_VALUE.fullmatch(core.lstrip("$%-")) or len(set(core) & set(_SIGNS)) > 1
    signs = len(set(core) & set(_SIGNS))
    return signs > 1 or bool(signs and quoted and _LOWER_CASE.search(core) and _UPPER_CASE.search(core))


def _in_its_string(text, at, word):
    """The word at `at` up to the end of the string that it stands in: a quote that is open in front of it, as in
    {"command": "redis-cli -a VALUE", "cwd": ...}, or a line end that is written out in there. Without the host,
    the closing tag or the next command behind it."""
    first = max(text.rfind("\n", 0, at) + 1, at - 2000)
    before = _ANY_QUOTE.findall(_APOSTROPHE.sub("", text[first:at]))
    for quote in _ANY_QUOTE.finditer(_INNER_QUOTE.sub(lambda m: "x" * len(m.group()), word)):   # one inside a string ends nothing
        if before.count(quote.group()) % 2:
            word = word[:quote.start()]
            break
    line_end = _WRITTEN.search(word)
    if line_end and any(before.count(quote) % 2 for quote in before):
        word = word[:line_end.start()]
    front = _BEHIND.sub("", word)
    return front if stands_alone(front, False) else word   # P@ssw0rd is no P at the host ssw0rd


def whole_values(text, start, end):
    """What the value at `start` can be as a whole, for a pattern that took it up to `end`: a string to its closing quote,
    a word to the next blank or to a sign that ends it; without its escapes, without the user in front of it."""
    if _ADDRESS_USER.search(text, max(0, start - 104), start):   # user:value@ in an address: the host behind it is no part of it
        text, start = text[start:end].removesuffix("@"), 0
        end = len(text)
    lead = _LEADS.match(text, start).end()
    if lead > start and text[lead - 1] in "\"'`":
        lead -= 1
        while text[lead - 1] == "\\":
            lead -= 1
    reads = [(_string_at(text, lead), True)]
    if start and text[start - 1] in "\"'`":   # the pattern began behind the quote
        first = start - 1
        while first and text[first - 1] == "\\":
            first -= 1
        reads.append((_string_at(text, first), True))
    user = _USER_PART.match(text, lead)
    if user:   # the user stands before the quote
        reads.append((_string_at(text, user.end()), True))
    scheme = _SCHEME.match(lower(text[lead:lead + 40]))
    bare = _BLANKS.match(text, lead + scheme.end() if scheme else lead)
    piece = text[start:end]
    if any(word for word, _ in reads):
        piece = piece[1:-1] if len(piece) > 1 and piece[0] in "\"'" and piece[0] == piece[-1] else ""
    elif bare:
        word = _in_its_string(text, bare.start(), bare.group()[:_MOST + 40])
        reads.append((_INNER_QUOTE.sub("'", word), False))   # -H 'X-Api-Key: it'\\''s'
        reads += [(part.group(), False) for part in (_BLANKS.match(word), _TO_A_QUOTE.match(word), _TO_AN_END.match(word)) if part]
    reads.append((piece, False))
    out = []
    for word, quoted in reads:
        scheme = _SCHEME.match(lower(word[:40]))
        word = word[scheme.end():] if scheme else word
        if not quoted:   # a sign behind it is mostly not its own
            word = word.rstrip(",;:.\"')]}`")
        for _ in range(3):
            user = _USER_PART.match(word)
            user = None if _AN_ADDRESS.match(word) else user
            for value in (word, word[user.end():] if user else ""):
                forms = [value, _PERCENT.sub(lambda m: chr(int(m.group(1), 16)), value), value.strip(".!?*~`")]
                if not quoted:   # ["value"], <value>, value,port=5: the signs round it can be its own or not
                    core = value.strip(_EDGES) if value[:1] in _EDGES else value
                    first = _FIRST_PART.match(core)
                    forms += [core, first.group() if first and core[first.end():first.end() + 1] != "(" else ""]   # f2(x) is code
                for form in forms:
                    if form not in out and stands_alone(form, quoted):
                        out.append(form)
            word = _unescaped(word)
    first, quoted = next(((word, quoted) for word, quoted in reads if word), ("", True))
    if not quoted:   # <password>V</password>: what the rule took ends where V does
        first = (piece if piece and first.startswith(piece) else first).strip(_EDGES)
    user = _USER_PART.match(first)
    first = first[user.end():] if user else first
    if first not in out and _plain_value(first):
        out.append(PLAIN + first)
    return out


def _plain_value(word):
    return 4 <= len(word) <= _MOST and word[0] not in "$-/." and (_LETTER.search(word) or _ONLY_DIGITS.fullmatch(word)) and not _PLAIN.fullmatch(lower(word)) and not _EACH_DAY.fullmatch(lower(word)) and not _ANY_MARK.search(word) and not (
        "_" in word and not _LOWER_CASE.search(word) and _NAME.search(lower(word)))   # not DB_PASSWORD


def plain_words(value, behind=False):
    """The plain words that a hidden value holds, also in base64, to name them where they stand again. The layout does not
    tell which is the secret ("**Password:** V", "string = V"), so: the first word, each one behind a sign, and of those
    behind a blank the first three that are not ordinary; more are a sentence. `behind`: only what stands behind a user or
    a secret's name."""
    value = _COLOR_WRITTEN.sub(" ", _PERCENT.sub(lambda m: chr(int(m.group(1), 16)), value[:_LONGEST_VALUE]))
    out, others, first, user = [], 0, 0, _USER_FIRST.match(value)
    names = list(_NAME_INSIDE.finditer(lower(value))) if behind else []
    for name, following in zip(names, [*names[1:], None]):   # **User:** bob **Password:** V, that no rule hid on its own
        rest = value[name.end() - 1:following.start() if following else None]
        out += plain_words(rest)[:1] if not _ANY_MARK.search(rest[:9]) else []
    for match in _IN_VALUE.finditer(value):
        word, at = _WIDE_ENDS.sub("", match.group(1)), match.start(1)
        words = [part for part in dict.fromkeys([word, *_WIDE_SIGNS.split(word)]) if _plain_value(part)]   # l’été, V—change it
        if not words or _NO_VALUE_NEXT.match(value, match.end()):
            continue
        sign = value[match.start():at]
        first = first or _BLANKS.match(value, at).end() * (not _ANY_MARK.search(value, 0, at))
        other = not _ORDINARY.fullmatch(lower(words[0]))
        others += other
        if sign[:1] in (":", "/") and user if behind else at < first or sign.strip(" \t\n([{<") or other and others < 4:
            out += [PLAIN + part for part in words]
    words = value.strip(" \t\n\"'")
    if " " in words and _WORDS.fullmatch(words) and not all(_ORDINARY.fullmatch(lower(word)) for word in words.split()):   # correct horse battery staple
        out.append(PLAIN + words)
    for match in _BASE64.finditer(value):
        word = match.group().rstrip("=")
        try:
            out += plain_words(base64.b64decode(word + "=" * (-len(word) % 4)).decode())
        except ValueError:
            continue
    return out


def key_rows(text):
    """The keys in groups there: as a whole, and each group to name it."""
    rows = [row for row in _KEY_ROW.findall(text) if GROUPED in row]
    return rows + [PLAIN + group for row in rows for group in row.split(GROUPED) if _plain_value(group)]


def _rows(text):
    """(start, end) of each row of groups of one length that looks like a key: ABCD EF2H IJKL."""
    for row in _ROW.finditer(text):
        groups, i = list(_GROUP.finditer(text, *row.span())), 0
        while i < len(groups):
            first, size = i, len(groups[i].group())
            while i < len(groups) and len(groups[i].group()) == size and not _another(text, groups[first].start(), groups[i]):
                i += 1
            n = i
            i += i == len(groups) - 1 and len(groups[i].group()) < size and not _another(text, groups[first].start(), groups[i])   # the last one can be shorter
            start, end = groups[first].start(), groups[i - 1].end()
            key = text[start:end]
            least = 3 if _VALUE_HERE.search(text, max(0, start - 9), start) else 4
            if 3 <= size <= 8 and _NOT_HEX.search(key) and (not (_LOWER_CASE.search(key) and _UPPER_CASE.search(key)) or _shuffled(key.replace(" ", ""))) and _made_groups([group.group() for group in groups[first:n]], least):
                yield start, end


def _another(text, start, group):
    """A word of small letters behind capitals: SETUP_KEY=ABCD EF2H IJKL acme."""
    return bool(_SMALL_WORD.fullmatch(group.group()) and _UPPER_CASE.search(text, max(start, group.start() - 30), group.start()))


def join_groups(text):
    """The text with each key that is written in groups as one word, so that no rule hides a part of it. Not a row that
    holds a group like a word (username netops01) or a name (HOST DB01 PASS X7K2) or hangs on a sign (blue-fox-QA1 SRV DB1): a rule reads these word by word."""
    out, last = [], 0
    for start, end in _rows(text):
        key = text[start:end]
        if _UPPER_CASE.search(key) and not any(_WORDISH.fullmatch(group) for group in key.split()) and not _NAME.search(lower(key)) and not _RUNS_ON.match(text, end) and text[start - 1:start] not in tuple("-._,/@#$%&!?+~\\"):
            out.append(text[last:start] + key.replace(" ", GROUPED))
            last = end
    return "".join(out) + text[last:]


def _made_groups(groups, least):
    """No row of ordinary words, also behind one value (TOKEN=k7x2p serve start), of web1 web2 web3 or of 1px 2px 3px."""
    mixed = any(_runs(group)[0] for group in groups) or least == 3 and not any(_LOWER_CASE.search(group) for group in groups)
    return len(groups) >= least and mixed and sum(not _WORDISH.fullmatch(group) for group in groups) > 1 and not all(_COUNTED.fullmatch(group) for group in groups)


def left_behind(text):
    """What stands in the finished text and can be a part of a hidden value, or a key in groups that no rule hid."""
    out = []
    for match in _GROUPS_BEHIND.finditer(text):
        groups = _GROUP.findall(match.group(1))
        size = len(groups[0])
        even = all(len(group) == size for group in groups[:-1]) and len(groups[-1]) <= size
        made = sum(not _WORDISH.fullmatch(group) and (len(groups) > 1 or not _ONLY_DIGITS.fullmatch(group)) for group in groups)
        if even and (made * 2 >= len(groups) or len(groups) > 2):
            out.append(PLAIN + match.group(1))
    for match in _LEFT_BEHIND.finditer(text):
        if not all(_ORDINARY.fullmatch(lower(word)) for word in match.group(1).split()):
            out.append(PLAIN + match.group(1))
    return out + [PLAIN + text[start:end] for start, end in _rows(text) if end - start > 13]


def in_addresses(text):
    """The passwords of scheme://user:password@host, up to the last @ of the word."""
    out = []
    for match in _IN_URL.finditer(text):
        if not _HOST_PORT.match(match.group(1)):
            out += whole_values(match.group(1), 0, len(match.group(1)))
    return out
