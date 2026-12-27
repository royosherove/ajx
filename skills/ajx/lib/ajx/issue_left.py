"""What is left: the words of a finished issue text that could still be a secret (see export_issue.py). Text has no
end of forms, so what no rule hides is named to the person who posts it. internal/export/issue_left.go gives the same list.

The question is turned round: each word of six signs or more with letters and digits, odd signs or changing case is
named, but for one that its look explains: a version, a date, a number with a unit, an option, a variable, a file, a
package, an ordinary word or name, a digest or an id with its name in front. A password that looks like one of these is
not seen. First come the words that look like a password and those that somebody typed (not a program's output); last
the words that stand in a crowd: many of one kind in lines that are alike, as in the log of an install."""

import re

from .issue_names import _MARKER, _runs, lower

_WORD = re.compile("[^ \t\u2502\u2551\u2192]+")
_STRING = re.compile("[^\"'`]+")
_STRING_OR_WORD, _SIGNED = re.compile("[^ \t\n\"'`]+"), re.compile("=|:-?")
_PIECE = re.compile("[^(){}<>|=\\[\\]\\\\/&?]+")   # Welcome@123 and Welcome:123 are still whole here
_PART = re.compile("[^,;(){}<>|=\\[\\]\\\\/:&?@]+")
_JOINED = re.compile("[,;(){}<>|=\\[\\]\\\\/:&?]")
_OPEN, _CLOSE = "([{<\"'`_", ",;:.)]}>\"'`_"
_ODD = "!@#$%^&*~?+"
_ID = "(?:[0-9a-f]{7,}|[0-9A-F]{7,}|[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12})"
_ID_NAME = "(?:^|[^a-z])(?:(?:sha[0-9]*|md5|digest|commit|tree|rev|revision)[\"'`]?[:= -]{1,3}|(?:etag|id|(?:trace|span|request|build|image|job|run)(?:[_-]?id)?)[\"'`]?[ ]?[:=-][ ]?)[\"'`(<]?|/[A-Za-z0-9_./-]+@"
_AN_ID, _ID_BEFORE = re.compile(_ID), re.compile("(?:" + _ID_NAME + ")\\Z")
_NAMED_ID = re.compile("(?:[a-z_./@-]*(?:" + _ID_NAME + "))" + _ID + "|(?:sha[0-9]+[:-]|h1:)[a-z0-9+/=]+")
_PLAIN = "(?:[A-Z]?[a-z]{2,}(?:[A-Z][a-z]{2,})*[0-9]?|[A-Z]{2,}[0-9]?|[A-Za-z]?[0-9]?)"
_NAMED = re.compile(
    "[$][{(]*[A-Za-z_][A-Za-z_.]*[0-9]?[A-Za-z_.]*[)}]*|%[A-Za-z_]+%?|--?[A-Za-z][A-Za-z-]*(?:=.*)?|[<>=~^v]*[0-9]+(?:[.][0-9]+)+(?:[-+.][A-Za-z0-9.+-]*|[a-z]{0,5}[0-9]*)|[0-9]{4}-[0-9]{2}(?:-[0-9TZ:._+-]*)?|[0-9.,:+-]+[A-Za-z%]{0,4}|0[xXob][0-9A-Fa-f]{1,16}"
    "|@?[A-Za-z][A-Za-z0-9_./-]*@[~^v]*[0-9]+(?:[.][0-9]+)+.*|@?[A-Za-z][A-Za-z0-9_.-]*/[A-Za-z0-9_./-]*@v?[0-9]{1,2}|[a-z-]+@v[0-9]{1,2}|(?:[a-z0-9]+-)+[a-z0-9]{8,10}-[a-z0-9]{5}"
    "|" + _PLAIN + "(?:[-_./]" + _PLAIN + ")*")
_PRODUCT = re.compile("[*]?u?int[0-9]+s?|float[0-9]+|(?:id_)?(?:linux|win|arm|amd|node|python|base|rsa|aes|oauth|fips|edwards|curve|macos|(?:ssh-)?ed|x|sha)[-_]?[0-9]+(?:[.][0-9]+)?(?:-(?:arm|x|amd)[0-9]+|[-_]64|-(?:cbc|ctr|gcm))?|ask-[0-9]{3}|#[0-9a-f]{6}", re.I)
_FILE = re.compile("[A-Za-z0-9_./@+-]*[.][a-z]{1,5}[0-9]?(?:(?::[0-9]+)+(?::[a-z]*)?)?")
_CALL = re.compile("[A-Za-z_.0-9]*[A-Za-z_]{3}[0-9]*[(\\[{]")
_QUOTED_IN, _SLASHED, _BASE64 = re.compile("[^\"'`][\"'`]+[^\"'`,;:)\\]}]"), re.compile("[A-Za-z0-9+/]{16,}"), re.compile("[A-Za-z0-9+/]{14,}={1,2}")
_NOT_ASCII = re.compile("[^\x00-\x7f]")
MOST_TOLD, _MOST_SHOWN, _MOST_LINES, _CROWD, _EXAMPLES = 20, 80, 5, 6, 3
_FENCE, _ALIKE = re.compile("`{3,}"), re.compile("[A-Za-z0-9_.+~-]*[0-9][A-Za-z0-9_.+~-]*|[a-z_.+~-]+")
_MARKED = re.compile(_MARKER.pattern + "|^removed>")   # one that was broken over two lines
_BOLD = ("**", "~~")
# Words with a number, as people make them: Welcome1, Summer-2024, 2024Silver, winter21monkey, P@ssword.
_BY_HAND = re.compile("[A-Z][a-z]{3,}[0-9]|[a-z]{6,}[0-9]|[a-z]{4,}[0-9][a-z]{4,}|[A-Z][a-z]+(?:[-_.][A-Z][a-z]+)+[-_.]?[0-9]|(?:[A-Za-z]{2,}[-_.])*[A-Za-z]{4,}(?:[-_.][A-Za-z]{2,})*[-_.]?[0-9]{2,}(?:[A-Za-z]{3,})?(?:[-_.][A-Za-z]{3,})*|[A-Z][a-z]{2}[0-9]{4}|[0-9]{2,}[A-Za-z]{4,}|[0-9]{4}[-_.][A-Za-z]{4,}|[A-Z][a-z]?[@$!][A-Za-z$]{3,}")
_WITH_SIGN = re.compile("[A-Z][a-z]{3,}[:;,][0-9]{2,4}")   # Welcome:123
_SIGN_IN = re.compile("[A-Za-z0-9][!#$%^&*~?+]+[A-Za-z0-9]")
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
    return int(mixed or low and up and bool(_SIGN_IN.search(word)))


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


def words_left(text):
    """[{"lines": [N, ...], "word": W}] for the text, the most likely first; "crowd": K for the words of one crowd."""
    found, crowds, fence, block, output, last = {}, {}, "", 0, False, ""
    for number, line in enumerate(text.split("\n"), 1):
        if fence:
            if line == fence:
                fence = ""
        elif _FENCE.match(line):
            fence, block, output = _FENCE.match(line).group(), block + 1, last == "Output:"
        last = line or last
        line = _MARKED.sub(lambda m: " " * len(m.group()), line)
        low, alike = lower(line), []

        def look(start, end, least=1):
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
                item[0] = max(item[0], score + 3 * (not output))
                if number not in item[1]:
                    item[1].append(number)
                if not alike:   # what the line looks like when each word is taken for any other
                    alike.append(" ".join(dict.fromkeys(_ALIKE.sub("a", line).split(" "))))
                crowd = (block, alike[0], lower(word) != word, any(c in _ODD for c in word), bool(_AN_ID.fullmatch(word)))
                item[2].add(crowd)
                crowds.setdefault(crowd, {})[word] = 1
            return score >= least
        for word in _WORD.finditer(line):
            text, count = word.group(), sum(len(item[1]) for item in found.values())
            least = 9 if "://" in text else 3 if text.count("/") > 1 else 1   # of an address the parts, of a path mostly too
            if _QUOTED_IN.search(text) and '":' not in text and not _CALL.match(text) and look(*word.span(), 4):
                continue
            if _NAMED_ID.fullmatch(lower(text.strip(_OPEN + _CLOSE))):
                continue
            for string in _STRING.finditer(line, *word.span()):
                if len(string.group()) <= _MOST_SHOWN and look(*string.span(), least):
                    continue
                for piece in _PIECE.finditer(line, *string.span()):
                    if len(piece.group()) <= _MOST_SHOWN and look(*piece.span()):
                        continue
                    for part in _PART.finditer(line, *piece.span()):
                        look(*part.span())
            if sum(len(item[1]) for item in found.values()) == count and _QUOTED_IN.search(text) and '":' not in text:
                look(*word.span(), 3)
    big = [crowd for crowd, words in crowds.items() if len(words) >= _CROWD]
    out = []
    for word, (score, at, kinds) in found.items():
        in_crowd = next((n for n, crowd in enumerate(big, 1) if crowd in kinds), 0) if kinds <= set(big) else 0
        out.append((in_crowd, -score, {"lines": at, "word": word, **({"crowd": in_crowd} if in_crowd else {})}))
    return [item for _, _, item in sorted(out, key=lambda item: item[:2])]


def _line(item):
    more = ", ..." if len(item["lines"]) > _MOST_LINES else ""
    return f"line {', '.join(map(str, item['lines'][:_MOST_LINES]))}{more}: "


def _short(word):
    return word[:_MOST_SHOWN] + "..." if len(word) > _MOST_SHOWN else word


def told(left, name):
    """The list for the terminal."""
    if not left:
        return f"AJX names no other word in {name}. That is no proof: it misses a password that looks like an ordinary word or name."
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
    return f"Words in {name} that AJX cannot tell from a secret, the most likely first. Do not post this file.\n\n" + "".join(_line(item) + item["word"] + "\n" for item in left)
