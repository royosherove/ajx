"""What is left: the words of a finished issue text that could still be a secret (see export_issue.py). Text has no
end of forms, so what no rule hides is named to the person who posts it. internal/export/issue_left.go gives the same list.

The question is turned round: each word of six signs or more with letters and digits, odd signs or changing case is
named, but for one that its look explains: a version, a date, a number with a unit, an option, a variable, a file, a
package, a call, an ordinary word or name, a digest or an id with its name in front. A password that looks like one of
these is not seen, but where it was hidden once and stands again. First come the words that look like a password and those that somebody typed (not a program's output); last
the words that stand in a crowd: many of one kind in lines that are alike, as in the log of an install."""

import re

from .issue_names import _MARKER, NO_CALL, PLAIN, _runs, lower

_WORD = re.compile("[^ \t\u2502\u2551\u2192]+")
_STRING = re.compile("[^\"'`]+")
_STRING_OR_WORD, _SIGNED = re.compile("[^ \t\n\"'`]+"), re.compile("=|:-?")
# A word is read in ever smaller parts: Welcome@123, Welcome:123 and Welcome,123 are whole in one of them.
_PARTS = tuple(re.compile("[^(){}<>|=\\[\\]\\\\/&?" + more + "]*[^(){}<>|=\\[\\]\\\\/&?@" + more + "]") for more in ("", ",;", ",;:@"))
# The signs that part it can be its own: silver&river, Tiger(moon)45. In a=1&b=2 they are not.
_QUERY, _UNPARTED = re.compile("[?&][A-Za-z0-9_.-]*=|&[a-z]+;"), re.compile("[^<>|=\\\\/,;:]+")
_AND = re.compile("[A-Za-z0-9][&?][A-Za-z0-9]|^[A-Za-z]+[&?@]\\Z")
_JOINED = re.compile("[,;(){}<>|=\\[\\]\\\\/:]")
_OPEN, _CLOSE = "([{<\"'`_", ",;:.)]}>\"'`_"
_ODD = "!@#$%^&*~?+"
_ID = "(?:[0-9a-f]{7,}|[0-9A-F]{7,}|[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12})"
_ID_NAME = "(?:^|[^a-z])(?:(?:sha[0-9]*|md5|digest|commit|tree|rev|revision)[\"'`]?[:= -]{1,3}|(?:etag|id|(?:trace|span|request|build|image|job|run)(?:[_-]?id)?)[\"'`]?[ ]?[:=-][ ]?)[\"'`(<]?|/[A-Za-z0-9_./-]+@"
_AN_ID, _ID_BEFORE = re.compile(_ID), re.compile("(?:" + _ID_NAME + ")\\Z")
_ID_IN = re.compile("(?:" + _ID_NAME + ")" + _ID)
_NAMED_ID = re.compile("(?:[a-z_./@-]*(?:" + _ID_NAME + "))" + _ID + "|(?:sha[0-9]+[:-]|h1:)[a-z0-9+/=]+")
_PLAIN = "(?:[A-Z]?[a-z]{2,}(?:[A-Z][a-z]{2,})*[0-9]?|[A-Z]{2,}[0-9]?|[A-Za-z]?[0-9]?)"
_NAMED = re.compile(
    "map\\[[A-Za-z]+\\][A-Za-z.*]*|(?:ctrl|alt|shift|cmd)[+][a-z+]+|[a-z0-9_./-]+@(?:latest|next|beta|canary|localhost)|[a-z0-9./-]+[+](?:xml|json|zip)|(?:feat|fix|chore|refactor|docs|build|ci|perf|test)[(][a-z-]+[)]!|[$][{(]*[A-Za-z_][A-Za-z_.]*[0-9]?[A-Za-z_.]*[)}]*|%[A-Za-z_]+%?|--?[A-Za-z][A-Za-z-]*(?:=.*)?|[A-Z]?[a-z]{1,3}:[0-9]+|[<>=~^v]*(?:[0-9]:)?[0-9]+(?:[.][0-9]+)+(?:[-+.~][A-Za-z0-9.+~-]*|[a-z]{0,5}[0-9]*)|[0-9]{4}-[0-9]{2}(?:-[0-9TZ:._+-]*)?|[0-9.,:+-]+[A-Za-z%]{0,4}|[+]?0[xXob][0-9A-Fa-f]{1,16}"
    "|@?[A-Za-z][A-Za-z0-9_./-]*@[~^v]*[0-9]+(?:[.][0-9]+)+.*|@?[A-Za-z][A-Za-z0-9_.-]*/[A-Za-z0-9_./-]*@v?[0-9]{1,2}|[a-z-]+@v[0-9]{1,2}|(?:[a-z0-9]+-)+[a-z0-9]{8,10}-[a-z0-9]{5}"
    "|" + _PLAIN + "(?:[-_./]" + _PLAIN + ")*")
_PRODUCT = re.compile("[*]?u?int[0-9]+s?|float[0-9]+|(?:id_)?(?:linux|win|arm|amd|node|python|base|rsa|aes|oauth|fips|edwards|curve|macos|(?:ssh-)?ed|x|sha)[-_]?[0-9]+(?:[.][0-9]+)?(?:-(?:arm|x|amd)[0-9]+|[-_]64|-(?:cbc|ctr|gcm))?|ask-[0-9]{3}|#[0-9a-f]{6}", re.I)
_FILE = re.compile("[A-Za-z0-9_./@+-]*[.][a-z]{1,5}[0-9]?(?:(?::[0-9]+)+(?::[a-z]*)?)?")
_CALL = re.compile("[A-Za-z_.0-9]*[A-Za-z_]{3}[0-9]*[(\\[{]")
_QUOTED_IN, _SLASHED, _BASE64 = re.compile("[^\"'`][\"'`]+[^\"'`,;:)\\]}]"), re.compile("[A-Za-z0-9+/]{16,}"), re.compile("[A-Za-z0-9+/]{14,}={1,2}")
_NOT_ASCII = re.compile("[^\x00-\x7f]")
MOST_TOLD, _MOST_SHOWN, _MOST_LINES, _CROWD, _EXAMPLES, _TYPED = 20, 80, 5, 6, 5, 10
_FENCE, _ALIKE = re.compile("`{3,}"), re.compile("[A-Za-z0-9_.+~-]+")
_NAME, _DIGITS = re.compile("[A-Za-z0-9#][A-Za-z0-9_.:+#-]*"), re.compile("[0-9]+")
_PACKAGE, _DIGIT_IN = re.compile("[a-z][a-z.+]*[0-9-][a-z0-9.+-]*(?::[a-z0-9]+)?"), re.compile("[0-9]")
_MARKED = re.compile(_MARKER.pattern + "|^removed>")   # one that was broken over two lines
_BOLD = ("**", "~~")
# Words with a number, as people make them: Welcome1, Summer-2024, 2024Silver, winter21monkey, P@ssword.
_BY_HAND = re.compile("[A-Z][a-z]{3,}[0-9]|[a-z]{6,}[0-9]|[a-z]{4,}[0-9][a-z]{4,}|[A-Z][a-z]+(?:[-_.][A-Z][a-z]+)+[-_.]?[0-9]|(?:[A-Za-z]{2,}[-_.])*[A-Za-z]{4,}(?:[-_.][A-Za-z]{2,})*[-_.]?[0-9]{2,}(?:[A-Za-z]{3,})?(?:[-_.][A-Za-z]{3,})*|[A-Z][a-z]{2}[0-9]{4}|[0-9]{2,}[A-Za-z]{4,}|[0-9]{4}[-_.][A-Za-z]{4,}|[A-Z][a-z]?[@$!][A-Za-z$]{3,}")
_LETTER = re.compile("[A-Za-z0-9]")
# What can hang in front of a word and is no part of it: the n of \\n, the p of -pV, the 0A of %0A, the 32m of [32mV.
_HANGS = re.compile("[^A-Za-z0-9 \t\n](?:[A-Za-z]|[A-Za-z0-9]*[0-9][A-Za-z0-9]*)\\Z")
_NEW_WORD = re.compile("[a-z][A-Z]")   # 'V' and then 'Error: refused', with no line end between
_SIGN_FIRST = re.compile("[!#%^&~*][A-Za-z0-9]|[A-Za-z0-9_.-]+[@?+*]\\Z")   # '!letmein', 'letmein?'
_WITH_SIGN = re.compile("[A-Z][a-z]{3,}[:;,][0-9]{2,4}")   # Welcome:123
_SIGN_IN = re.compile("[A-Za-z0-9][!@#$%^&*~?+]+[A-Za-z0-9]|[A-Za-z0-9][!#$%^&~]+\\Z|^![a-z]{5,}\\Z")   # silver#river, letmein!
_CODE = re.compile("[0-9]{4,8}|[A-Za-z0-9]{3,6}(?:-[A-Za-z0-9]{3,6})+")
_CODE_BEFORE = re.compile("(?:^|[^a-z])(?:pin|otp|passcode|(?:one-time|verification|recovery|backup|security|2fa|mfa|login|your) codes?)[^a-z0-9]{1,4}(?:(?:is|was|of)[^a-z0-9]{1,3})?\\Z")


def _made(word, before):
    """How made a word looks: 0 for one that somebody wrote or that its look or its place names."""
    word = _NOT_ASCII.sub("z", word)
    if _CODE.fullmatch(word) and _CODE_BEFORE.search(before):
        return 3
    if _BY_HAND.fullmatch(word) and not _PRODUCT.fullmatch(word):
        return 5
    if _WITH_SIGN.fullmatch(word) and "file:" not in word:
        return 1
    if len(word) < 6 or _PRODUCT.fullmatch(word) or _NAMED.fullmatch(word) or _NAMED_ID.fullmatch(lower(word)):
        return 0
    mixed, size, runs = _runs(word)
    low, up = word.upper() != word, lower(word) != word
    if _AN_ID.fullmatch(word) and (len(word) < 11 and not (low and up) or _ID_BEFORE.search(before) and "session" not in before):
        return 0
    if _BASE64.fullmatch(word) or _SLASHED.fullmatch(word) and low and up and size * 10 <= runs * 29:
        return 3
    if low and up and (mixed or size >= 12 or size >= 8 and size * 10 <= runs * 16) and size * 10 <= runs * 23:
        return 4 if size * 10 <= runs * 18 else 3
    if NO_CALL.fullmatch(word):
        return 2
    if _FILE.fullmatch(word) or _CALL.match(word):
        return 0
    if mixed and size > 3 and any(c in _ODD for c in word[1:]):
        return 2 if _JOINED.search(word) else 3
    if low and up and len(word) >= 8 and len(set(word) & set(_ODD)) > 1:
        return 2
    if low and up and (mixed or size >= 12) and size * 10 <= runs * 29:
        return 2
    if _JOINED.search(word):
        return 0
    if mixed and runs > 2 and (size >= 10 and size <= runs * 4 or size >= 8 and size * 10 <= runs * 27 or runs > 3 and size == len(word)):
        return 2
    return int(mixed or bool(_SIGN_IN.search(word)) or before[-1:] in tuple("\"'`/=") and bool(_SIGN_FIRST.match(word)))


def made_in(value):
    """The words that look made in what was taken for a value: V of ('app', 'V'), ${X:-V}, s/X=.*/X=V/, app / V, sa;password=V;x=1."""
    out = []
    for match in _STRING_OR_WORD.finditer(value[:600]):
        for start in [match.start()] + [m.end() for m in _SIGNED.finditer(value, *match.span())][:8]:
            word = value[start:match.end()]
            for form in (word, word.partition(";")[0], word.rstrip("/|#")):
                form = form.lstrip(_OPEN + "-").rstrip(_CLOSE)
                if form not in out and len(form) <= 300 and "/" not in form and not _AN_ID.fullmatch(form) and 1 < _made(form, "") < 5:   # a path or an id is only named
                    out.append(form)
    return out


def _looks(line):
    """(what the line looks like when each word with a digit is taken for any other, where these words begin)"""
    words = [word for word in line.split(" ") if word]
    if 4 <= (names := sum(bool(_PACKAGE.fullmatch(word)) for word in words)) and names * 2 >= len(words) and all(map(_NAME.fullmatch, words)):
        return "a list of packages", []
    return _ALIKE.sub(lambda m: "0" if _DIGIT_IN.search(m.group()) else m.group(), line), [m.start() for m in _ALIKE.finditer(line) if _DIGIT_IN.search(m.group())]


def _stands(text, start, end):
    """A hidden word is whole there and no piece of another one, as art in start and postgres in postgresql are: no letter goes on
    behind it but a new word's capital, and what touches it in front is no word, or it is too long to stand in one by chance."""
    if _LETTER.match(text, end) and not _NEW_WORD.match(text, end - 1):
        return False
    return end - start >= 8 or not _LETTER.match(text, start - 1) or bool(_HANGS.search(text[max(0, start - 9):start]))


def words_left(text, hidden=()):
    """[{"lines": [N, ...], "word": W}] for the text, the most likely first; "crowd": K for the words of one crowd.
    `hidden`: what was hidden somewhere; a plain word of these (PLAIN) that stands elsewhere is named."""
    found, crowds, fence, block, last, whole_text = {}, {}, "", 0, "", text
    typed = {0: 0}   # the lines of each block that is no output
    for number, line in enumerate(text.split("\n"), 1):
        if fence:
            if line == fence:
                fence = ""
            elif block in typed:
                typed[block] += 1
        elif _FENCE.match(line):
            fence, block = _FENCE.match(line).group(), block + 1
            if last != "Output:":
                typed[block] = 0
        last = line or last
        line = _MARKED.sub(lambda m: " " * len(m.group()), line)
        low, looks = lower(line), None

        def look(start, end, least=1):
            nonlocal looks
            while start < end and line[start] in _OPEN:
                start += 1
            while end > start and line[end - 1] in _CLOSE:
                end -= 1
            start += 2 * (line[start:start + 2] in _BOLD and end - start > 4)   # Markdown
            end -= 2 * (line[end - 2:end] in _BOLD and end - start > 4)
            word = line[start:end]
            score = _made(word, low[max(0, start - 60):start])
            if score >= least:
                item = found.setdefault(word, [0, [], set()])
                up, odd = lower(word) != word, any(c in "!@#$%^&*?" for c in word)
                item[0] = max(item[0], score + 2 * odd + up)
                if number not in item[1]:
                    item[1].append(number)
                looks = looks or _looks(line)
                crowd = (block, looks[0], sum(at < start for at in looks[1]), up, odd, bool(_AN_ID.fullmatch(word)))   # one kind of word in one column
                item[2].add(crowd)
                crowds.setdefault(crowd, {})[word] = 1
            return score >= least

        def parts(start, end, size=0):
            for part in _PARTS[size].finditer(line, start, end):
                if (size < 2 and len(part.group()) > _MOST_SHOWN or not look(*part.span())) and size < 2:
                    parts(*part.span(), size + 1)
        for word in _WORD.finditer(line):
            text, count = word.group(), sum(len(item[1]) for item in found.values())
            least = 9 if "://" in text else 3 if text.count("/") > 1 else 1   # of an address the parts, of a path mostly too
            if _QUOTED_IN.search(text) and '":' not in text and not _CALL.match(text) and look(*word.span(), 4):
                continue
            if _NAMED_ID.fullmatch(lower(text.strip(_OPEN + _CLOSE))):
                continue
            for string in _STRING.finditer(line, *word.span()):
                if len(string.group()) > _MOST_SHOWN or not look(*string.span(), least):
                    parts(*string.span())
            for part in () if _QUERY.search(text) else _UNPARTED.finditer(line, *word.span()):
                if len(part.group()) <= _MOST_SHOWN and (_AND.search(part.group()) or NO_CALL.fullmatch(part.group().strip(_OPEN + _CLOSE))):
                    look(*part.span())
            if sum(len(item[1]) for item in found.values()) == count and _QUOTED_IN.search(text) and not _ID_IN.search(lower(text)):
                look(*word.span(), 3)
    line = _MARKED.sub(lambda m: " " * len(m.group()), whole_text)
    for word in dict.fromkeys(" ".join(value[1:].split()) for value in hidden if value[0] == PLAIN):
        def named(row):
            word, word_in = " ".join(row), re.compile("[ \t\n]+".join(map(re.escape, row)))
            at = [m.start() for m in word_in.finditer(line, max(0, line.find("\n\n# "))) if _stands(line, *m.span())]   # behind the words of our own
            if at and word not in found:
                found[word] = [9, list(dict.fromkeys(whole_text.count("\n", 0, start) + 1 for start in at)), {(-1, word, 0, False, False, False)}]
            return at
        row = word.split(" ")
        pieces = [row[i:i + 4] for i in range(len(row) - 3)] if len(row) > 8 else []   # a long one can be cut in the text: what stands first and last of it
        named(row) or any(map(named, pieces)) and any(map(named, reversed(pieces)))
    big = [crowd for crowd, words in crowds.items() if len(words) >= _CROWD]
    out, stems = [], {}   # web11, web12, dragon22: the one that is unlike the others of its crowd comes first
    for word, (score, at, kinds) in found.items():
        if any(typed.get(crowd[0], _TYPED + 1) <= _TYPED for crowd in kinds):   # a longer one is a log that somebody pasted
            score += 3
        in_crowd = next((n for n, crowd in enumerate(big, 1) if crowd in kinds), 0) if kinds <= set(big) else 0
        in_crowd and stems.setdefault(in_crowd, {}).setdefault(_DIGITS.sub("", word), []).append(word)
        out.append((in_crowd, -score, {"lines": at, "word": word, **({"crowd": in_crowd} if in_crowd else {})}))
    return [item for _, _, item in sorted(out, key=lambda item: (item[0], len(stems[item[0]][_DIGITS.sub("", item[2]["word"])]) if item[0] else 0, item[1]))]


HEX_ROW = re.compile("[0-9A-Fa-f]{2}(?::[ \t]*[0-9A-Fa-f]{2}){7,}")   # 8 pairs or more: no MAC address, no time
_ROW_GOES_ON = re.compile("(?:[0-9A-Fa-f]{2}:){2}<secret removed>|[0-9A-Fa-f]{2}(?::[0-9A-Fa-f]{2})+[^0-9A-Za-z]*$|^[ \t]*[0-9A-Fa-f]{2}$|^[^0-9A-Za-z]*<secret removed>[^0-9A-Za-z]*$")   # one that is half hidden, the short last one

# Eight bytes or more as programs print them. Pairs with a colon: 79:42, 79 : 42, 0x79:0x42. With other signs, also in groups
# of 4 and 8: 79 42, 0x79, 0x42, 7942 1f03. After a backslash, with the letters that need none: \x79B\x1f.
_PAIR, _X, _FROM, _TO = "[0-9A-Fa-f]{2}", "(?:0?[xX]|u00)?", "(?:^|[^0-9A-Za-z]|\\\\t)", "(?:[^0-9A-Za-z]|$)"
_COLONS = re.compile(_FROM + "(" + _X + _PAIR + "(?:[ \t\"']{0,3}(?::|\\\\{1,8}u003[aA])[^0-9A-Za-z\n]{0,4}" + _X + _PAIR + "){7,})")
_GROUPS = re.compile(_FROM + "(" + _X + _PAIR + "(?:(?:[^0-9A-Za-z:\n-]|\\\\{1,8}t){1,6}" + _X + _PAIR + "){7,}(?:-" + _PAIR + "(?:[^0-9A-Za-z:\n-]{1,6}" + _PAIR + ")*)*|"
                     + "|".join(f"{_X}[0-9A-Fa-f]{{{size}}}(?:[^0-9A-Za-z:.#\n-]{{1,6}}{_X}[0-9A-Fa-f]{{{size}}}){{3,}}" for size in (4, 8)) + ")" + _TO)
_ESCAPE = "\\\\{1,8}(?:(?:x|u00)[0-9A-Fa-f]{2}|[0-3][0-7]{2})"
_ESCAPES, _ONE_ESCAPE = re.compile("(" + _ESCAPE + "(?:[^\n\"\\[]{0,8}?" + _ESCAPE + "){4,})"), re.compile(_ESCAPE)
_LETTER_OF_HEX, _DIGIT_OF_HEX = re.compile("[A-Fa-fxXu]"), re.compile("[0-9xXu]")   # a row of digits alone is a table of numbers
_OCTALS = re.compile(_FROM + "([0-3][0-7]{2}(?:[ ]{1,2}[0-3][0-7]{2}){7,})" + _TO)
# A row of a dump begins with its place: 00000010: 7942, 0000020 171 102, 0010 - 79 42, 0x0010:  7942. od -c has a cell of four signs for each byte.
_PLACE = "(?:^|[^0-9A-Za-z.,:_/-]|\\\\t)(?:0[xX][0-9A-Fa-f]{4,16}:?|0[0-9A-Fa-f]{5,15}:?|0[0-9A-Fa-f]{3,4}(?::| -))"
_BLANK, _WORD_OF_HEX = "[ \t|\u2502\u250a]", "(?:0[xX])?([0-9A-Fa-f]{2,22})"
_DUMP_ROW = re.compile("(" + _PLACE + ")(?:((?: {3}[^\n]| {2}[^ \n]{2}| [^ \n]{3}){2,})|" + _BLANK + "+(?:(" + _WORD_OF_HEX + "(?:" + _BLANK + "{1,4}" + _WORD_OF_HEX + ")*)|" + _MARKER.pattern + "))")
_HEX_WORD, _PLACE_DIGITS = re.compile(_WORD_OF_HEX), re.compile("[0-9A-Fa-f]{4,}")
_BESIDE = re.compile(_FROM + "((?:" + _PAIR + "){1,4}(?:[ ]{1,2}(?:" + _PAIR + "){1,4})+)" + "(?:[^0-9A-Za-z_]|$)")   # four bytes or more, beside or below something hidden: only named
_ONLY_BYTES = re.compile("[^0-9A-Za-z]*" + _X + "(?:" + _PAIR + "){1,4}(?:[^0-9A-Za-z:.\n-]{1,6}" + _X + "(?:" + _PAIR + "){1,4})*[^0-9A-Za-z]*")


def dump_row(line):
    """(where the place ends, the digits of the place, the span of its bytes or None, how many bytes, is it surely one), or None.
    A number and a word do not make a dump of a table: the words are of one size and eight bytes or more."""
    row = _DUMP_ROW.search(line)
    if not row:
        return None
    place, colon = _PLACE_DIGITS.search(row.group(1)).group(), row.group(1)[-1] in ":-"
    steady = colon or place[-1] in "08"
    if cells := row.group(2):
        size = len(cells) // 4
        return (row.end(1), place, row.span(2), size, steady and size >= 8) if len(cells) - cells.count(" ") >= size // 2 else None
    if not row.group(3):
        return row.end(1), place, None, 0, False
    words, after = [m.span(1) for m in _HEX_WORD.finditer(line, *row.span(3))], line[row.end():row.end() + 1]
    sizes = [end - start for start, end in words]
    same = next((n for n, size in enumerate(sizes) if size != sizes[0]), len(sizes))
    if same == len(sizes) and (after.isascii() and after.isalnum() or after and after in ":-./,=" and same * sizes[0] < 16):   # 10:00:01, 12abx
        same -= 1
    elif same < len(sizes) and sizes[same] < sizes[0] and not (same == len(sizes) - 1 and after.isascii() and after.isalnum()):   # the short last one
        same += 1
    if not same:
        return None
    count = sum(sizes[:same])
    sure = count >= 16 and steady and (sizes[0] in (2, 3, 4, 6, 8, 11) or colon and sizes[0] in (16, 22)) or colon and len(place) == 8 and sizes[0] == 4
    return row.end(1), place, (words[0][0], words[same - 1][1]), count // 2, sure


def next_row(before, after, squeezed=False):
    """`after` is the place of the row below `before` in one dump: up to 64 bytes on, in hex, octal or decimal, or more behind the
    * that stands for equal rows. The addresses of a table (readelf -S) go on by any number."""
    for base in (16, 10, 8):
        try:
            step = int(after, base) - int(before, base)
        except ValueError:
            continue
        if step > 0 and (squeezed or step <= 64):
            return True
    return False


def byte_runs(line):
    """[(start, end)] of the runs of eight bytes or more in a line."""
    runs = [m.span(1) for m in _COLONS.finditer(line)] or [m.span() for m in HEX_ROW.finditer(line)]
    runs += [m.span(1) for m in _GROUPS.finditer(line) if _LETTER_OF_HEX.search(m.group(1)) and _DIGIT_OF_HEX.search(m.group(1))]
    runs += [m.span(1) for m in _OCTALS.finditer(line)]
    runs += [m.span() for m in _ESCAPES.finditer(line) if len(_ONE_ESCAPE.sub("x", m.group())) >= 8]
    if not runs and (row := dump_row(line)) and row[4] and row[3] >= 8:
        runs = [row[2]]
    out = []
    for start, end in sorted(runs):   # \x79\x42 is both
        first, stop = out.pop() if out and start < out[-1][1] else (start, end)
        out.append((first, max(stop, end)))
    return out


def rows_left(text):
    """[{"lines": [N, ...], "word": the first signs, "key": True}]: the rows of bytes, as of a key or a dump that a tool
    printed. Rows below each other are one."""
    out, last, above, sizes, near = [], -1, [], 0, False   # above: rows that are too short to be named, or hold digits alone, till they are eight bytes or one follows
    for number, line in enumerate(text.split("\n"), 1):
        runs, hidden = byte_runs(line), "<secret removed>" in line
        if not runs and (hidden or near) and (beside := _BESIDE.search(line)) and len(beside.group(1).replace(" ", "")) >= 8:
            place = dump_row(line)
            if place and place[3] >= 4 or _LETTER_OF_HEX.search(beside.group(1)) and _DIGIT_OF_HEX.search(beside.group(1)):
                runs = [beside.span(1)]
        near = hidden or bool(runs)
        row = None if hidden or runs else dump_row(line)
        only = None if hidden or runs or row and row[2] else _ONLY_BYTES.fullmatch(line)
        dumped, below = bool(row and row[2] or only), last == number - 1
        if dumped and not below:
            if above and not (next_row(above[-1][1], row[1]) if row and above[-1][1] else not row and not above[-1][1]):
                above, sizes = [], 0
            if row or max(map(len, re.findall("[0-9A-Fa-f]+", line))) <= 4:
                sizes += row[3] if row else len(re.findall("[0-9A-Fa-f]{2}", line))
            above.append((number, row and row[1], line[row[2][0]:row[2][1]] if row else line.strip()))
            words = " ".join(word for _, _, word in above)
            if sizes >= 8 and (not above[0][1].strip("0") if row else _LETTER_OF_HEX.search(words) and re.search("[0-9]", words)):   # xxd -c 4, one byte in each line
                runs = [(0, 0)]
        if runs and not below:
            start, end = runs[0]
            out.append({"lines": [n for n, _, _ in above if n < number], "word": (line[start:min(end, start + 23)] if end else words[:23]).strip() + "...", "key": True})
        if runs or below and (dumped or _ROW_GOES_ON.search(line)):
            out[-1]["lines"].append(number)
            last = number if runs or dumped or hidden else 0   # below the short one comes no other: 10:00:01 can end each line of a log
        if runs or below or not dumped:
            above, sizes = [], 0
    return out


def _line(item, most=_MOST_LINES):
    return f"line {', '.join(map(str, item['lines'][:most]))}{', ...' if len(item['lines']) > most else ''}: "


def _short(word):
    return word[:_MOST_SHOWN] + "..." if len(word) > _MOST_SHOWN else word


def _ranges(item):
    """lines 5 to 9: """
    first, last = item["lines"][0], item["lines"][-1]
    return f"lines {first} to {last}: " if last > first else f"line {first}: "


def told(left, name):
    """The list for the terminal."""
    keys, left = [item for item in left if "key" in item], [item for item in left if "key" not in item]
    if keys:
        return "\n".join([*([told(left, name)] if left else []), f"In {name}, each of these rows of bytes could be a key, a password or only a fingerprint. Take out what is a secret before you post, and the rows right above and below that belong to it:",
                          *("  " + _ranges(item) + item["word"] for item in keys)])
    if not left:
        return f"AJX names no word in {name}. That proves nothing."
    if len(left) <= MOST_TOLD:
        return "\n".join([f"Still in {name}, and AJX cannot tell what they are. Most are harmless; take out what is a secret before you post:",
                          *("  " + _line(item) + _short(item["word"]) for item in left)])
    alone, crowds = [item for item in left if "crowd" not in item], {}
    for item in left[len(alone):]:
        crowds.setdefault(item["crowd"], []).append(item)
    lines = ["  " + _line(item) + _short(item["word"]) for item in alone[:MOST_TOLD]]
    if len(alone) > MOST_TOLD:
        lines.append(f"  and {len(alone) - MOST_TOLD} more like these")
    for crowd in crowds.values():
        numbers = [n for item in crowd for n in item["lines"]]
        lines.append(f"  lines {min(numbers)} to {max(numbers)}: {len(crowd)} words in lines that are alike, such as {', '.join(_short(item['word']) for item in crowd[:_EXAMPLES])}")
    return "\n".join([f"Still in {name} are {len(left)} words, and AJX cannot tell what they are. Most are harmless; take out what is a secret before you post. The most likely first:",
                      *lines, f"All {len(left)} words are in {file_name(name)}, in the same folder. Look there too before you post."])


def file_name(name):
    return name.replace("-issue.md", "-words.txt")


def whole(left, name):
    """The list for a file beside the text."""
    return f"Words in {name} that AJX cannot tell from a secret, the most likely first. Do not post this file.\n\n" + "".join(_line(item, len(item["lines"])) + item["word"] + "\n" for item in left)
