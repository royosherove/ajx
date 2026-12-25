package util

import (
	"bytes"
	"regexp"
	"strings"
	"sync"
)

// CredentialPatterns are (heuristic) phrases that cloud/SaaS CLIs and SDKs
// print when they cannot authenticate...
var CredentialPatterns = []string{
	`\b(NoCredentials|NoCredentialsError|NoCredentialProviders|CredentialsError|CredentialsProviderError|` +
		`ExpiredToken|ExpiredTokenException|InvalidClientTokenId|UnrecognizedClientException|InvalidAccessKeyId|` +
		`SignatureDoesNotMatch|AuthFailure|InvalidIdentityToken|ExpiredAuthenticationToken|` +
		`InvalidAuthenticationToken|UNAUTHENTICATED|ENEEDAUTH)\b`,
	`Unable to locate credentials`,
	`The config profile \(.+\) could not be found`,
	`(?i)\bcould not load credentials from any providers\b`,
	`(?i)\bno valid credential sources found\b`,
	`(?i)\bunable to resolve AWS account to use\b`,
	`(?i)\bfailed to refresh cached credentials\b`,
	`(?i)\bsecurity token included in the request is (invalid|expired)\b`,
	`(?i)\b(token|credentials?)( has| have| is)? expired\b`,
	`(?i)\bSSO session\b.*\b(expired|invalid)\b`,
	`(?i)\breauthentication (failed|required)\b`,
	`(?i)\bdo not currently have an active account\b`,
	`(?i)\b(run|running|use)\b[:\s` + "`" + `'"$]*(aws (sso )?login|aws configure|gcloud auth|az login|gh auth login|` +
		`(vercel|netlify|firebase|heroku|npm|docker|fly|flyctl|wrangler|doctl|supabase|railway) login)\b`,
	`(?i)\bno (existing |valid )?credentials (found|provided|available)\b`,
	`(?i)could not (automatically determine|find default) credentials`,
	`(?i)\byou must be logged in to the server\b`,
	`\bnpm (ERR!|error) code E401\b`,
	`(?i)\bbad credentials\b`,
	`\bAADSTS\d{5,}\b`,
}

// PermissionPatterns are printed when they are authenticated but not allowed
// (cleanup is just as incomplete).
var PermissionPatterns = []string{
	`\b(AccessDenied|AccessDeniedException|UnauthorizedOperation|AuthorizationError|AuthorizationFailed|` +
		`PERMISSION_DENIED)\b`,
	`(?i)\bis not authorized to perform\b`,
	`(?i)\bnot (logged|signed) in\b`,
	`(?i)\bauthentication (failed|required)\b`,
	`(?i)\b(401 Unauthorized|403 Forbidden|HTTP 40[13])\b`,
}

// authErrorLine is all of them in one: a line is looked at once.
var authErrorLine = regexp.MustCompile("(?:" + strings.Join(append(append([]string{}, CredentialPatterns...), PermissionPatterns...), ")|(?:") + ")")

// SplitLines is Python's str.splitlines().
func SplitLines(text string) []string {
	var out []string
	start := 0
	rs := []rune(text)
	for i := 0; i < len(rs); i++ {
		switch rs[i] {
		case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			out = append(out, string(rs[start:i]))
			if rs[i] == '\r' && i+1 < len(rs) && rs[i+1] == '\n' {
				i++
			}
			start = i + 1
		}
	}
	if start < len(rs) {
		out = append(out, string(rs[start:]))
	}
	return out
}

// AuthErrorLines are lines of command output that look like a credential or
// permission failure (heuristic), at most 5.
func AuthErrorLines(texts ...string) []string { return AuthErrorLinesN(5, texts...) }

// AuthErrorLinesN is AuthErrorLines with an explicit limit.
func AuthErrorLinesN(limit int, texts ...string) []string {
	return authErrorLines(limit, 240, texts...)
}

func authErrorLines(limit, width int, texts ...string) []string {
	hits := []string{}
	for _, text := range texts {
		for _, line := range SplitLines(ansiCodes.ReplaceAllString(text, "")) {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			clipped := Clip(line, width)
			if Contains(hits, clipped) {
				continue
			}
			if authErrorLine.MatchString(line) {
				hits = append(hits, clipped)
			}
		}
	}
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

// ansiCodes are the colour codes of a terminal: in front of a name they would
// hide where the name begins.
var ansiCodes = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)

// authWords: a line that fits one of the patterns above holds one of these, in
// any case. They are looked for first, because the patterns are slow and an
// output can be long.
var authWords = wordList("credential|expired|invalidclienttokenid|unrecognizedclientexception|" +
	"invalidaccesskeyid|signaturedoesnotmatch|authfailure|invalididentitytoken|invalidauthenticationtoken|" +
	"unauthenticated|eneedauth|config profile|unable to resolve aws account|security token included|sso session|" +
	"authentication failed|authentication required|active account|login|aws configure|gcloud auth|logged in|" +
	"signed in|code e401|aadsts|accessdenied|unauthorizedoperation|authorizationerror|authorizationfailed|" +
	"permission_denied|not authorized to perform|401 unauthorized|403 forbidden|http 40")

// authPhrases are the longer ones, for one line: few lines without an error
// hold one of them.
var authPhrases = wordList("nocredential|credentialserror|credentialsprovidererror|expiredtoken|invalidclienttokenid|" +
	"unrecognizedclientexception|invalidaccesskeyid|signaturedoesnotmatch|authfailure|" +
	"invalididentitytoken|expiredauthenticationtoken|invalidauthenticationtoken|unauthenticated|" +
	"eneedauth|unable to locate credentials|config profile|not load credentials|valid credential sources|" +
	"unable to resolve aws account|refresh cached credentials|security token included|token expired|" +
	"token has expired|token have expired|token is expired|credential expired|credential has expired|" +
	"credential have expired|credential is expired|credentials expired|credentials has expired|" +
	"credentials have expired|credentials is expired|sso session|authentication failed|" +
	"authentication required|active account|aws login|sso login|aws configure|gcloud auth|az login|" +
	"gh auth login|vercel login|netlify login|firebase login|heroku login|npm login|docker login|" +
	"fly login|flyctl login|wrangler login|doctl login|supabase login|railway login|credentials found|" +
	"credentials provided|credentials available|determine credentials|default credentials|logged in|" +
	"signed in|code e401|bad credentials|aadsts|accessdenied|unauthorizedoperation|authorizationerror|" +
	"authorizationfailed|permission_denied|not authorized to perform|401 unauthorized|403 forbidden|" +
	"http 401|http 403")

func wordList(words string) (out [][]byte) {
	for _, word := range strings.Split(words, "|") {
		out = append(out, []byte(word))
	}
	return out
}

const (
	authKept    = 1000 // different lines that are kept: who asks may leave some out
	authWindow  = 8000 // bytes of a line that are looked at in one piece
	authOverlap = 1000 // of them again with the next piece
)

// AuthScan finds the AuthErrorLines in all of an output while it is written,
// and keeps only those lines. The Python CLI does the same in
// lib/ajx/auth_lines.py.
type AuthScan struct {
	mu     sync.Mutex
	rest   []byte // the start of a line that has no end yet
	lines  []string
	seen   map[string]bool // the same before the values were hidden
	passed int
}

func (s *AuthScan) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(p)
	for len(p) > 0 && len(s.lines) < authKept {
		piece := p[:min(len(p), 1<<16)]
		p = p[len(piece):]
		s.rest = append(s.rest, piece...)
		end := bytes.LastIndexAny(s.rest, "\r\n") + 1
		s.look(s.rest[:end])
		rest := s.rest[end:]
		for len(rest) > authWindow {
			s.look(rest[:authWindow])
			rest = rest[authWindow-authOverlap:]
		}
		s.rest = append(s.rest[:0], rest...)
	}
	return n, nil
}

func (s *AuthScan) look(text []byte) {
	if !holdsOne(text, authWords) || !holdsOne(text, authPhrases) {
		return
	}
	for _, line := range bytes.FieldsFunc(text, func(c rune) bool { return c == '\n' || c == '\r' }) {
		for ; len(line) > authWindow; line = line[authWindow-authOverlap:] {
			s.add(line[:authWindow])
		}
		s.add(line)
	}
}

func holdsOne(text []byte, words [][]byte) bool {
	if bytes.IndexByte(text, 0x1b) >= 0 {
		text = ansiCodes.ReplaceAll(text, nil)
	}
	text = bytes.ToLower(text)
	for _, word := range words {
		if bytes.Contains(text, word) {
			return true
		}
	}
	return false
}

func (s *AuthScan) add(line []byte) {
	if len(s.lines) >= authKept || !holdsOne(line, authPhrases) {
		return
	}
	for _, found := range authErrorLines(5, 480, ansiCodes.ReplaceAllString(toValidUTF8(string(line)), "")) { // the end of a value that is cut there is dropped below
		if s.seen[found] || s.passed >= 5 && PassedTest.MatchString(found) {
			continue // to hide takes its time: once for a line, and only what is kept of it
		}
		if s.seen == nil {
			s.seen = map[string]bool{}
		}
		s.seen[found] = true
		found = Clip(HideLine(found), 240)
		if !Contains(s.lines, found) && !(PassedTest.MatchString(found) && s.passed >= 5) {
			if PassedTest.MatchString(found) {
				s.passed++ // a long list of them must not fill the place of an error
			}
			s.lines = append(s.lines, found)
		}
	}
}

// Lines are what was found up to now, a last line without an end included.
func (s *AuthScan) Lines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.look(s.rest)
	return append([]string(nil), s.lines...)
}

// AuthSeen is where a command's result holds what an AuthScan found in its
// outputs: stream to lines. It is there only when something was found, and it
// is not for a record: AuthErrorsOf takes it out.
const AuthSeen = "auth_lines_seen"

// NoteAuthLines puts what was found into a command's result.
func NoteAuthLines(res M, stdout, stderr *AuthScan) {
	seen := M{}
	for name, scan := range map[string]*AuthScan{"stdout": stdout, "stderr": stderr} {
		if lines := scan.Lines(); len(lines) > 0 {
			seen[name] = List(lines)
		}
	}
	if len(seen) > 0 {
		res[AuthSeen] = seen
	}
}

// AuthErrorsOf are the credential and permission errors in the named outputs
// of a command, at most 5, wherever they stood in them. For a result that was not made by
// RunShell or an environment (a check plugin's own) the stored text is looked at.
func AuthErrorsOf(res M, streams ...string) []string {
	return authErrorsOf(res, false, streams...)
}

// PassedTest is how test runners begin or end the line of a test that passed.
var PassedTest = regexp.MustCompile(`^\s*([✓✔√]|ok \d|(--- )?PASS(ED)?\b)|\b(PASSED|ok)\s*(\[\s*\d+%\])?$`)

// CheckAuthErrorsOf is AuthErrorsOf for the error output of a check, where a
// test suite can report. The line of a passed test ("returns 401 Unauthorized
// ... ok") is no error. An error before the stored end of the output counts
// unless the command ended with 0 and does not hide the exit code of a program
// in it: then that code says that it worked, whatever a test logged.
func CheckAuthErrorsOf(res M, command string) []string {
	if exitCodeSpeaks(res, command) {
		delete(res, AuthSeen)
	}
	return authErrorsOf(res, true, "stderr")
}

func exitCodeSpeaks(res M, command string) bool {
	code, ok := Num(res["exit_code"])
	return ok && code == 0 && !hidesExitCode(command)
}

// AuthLinesSeen are the errors that a check printed on one stream before the
// stored end of its output, where they count (see CheckAuthErrorsOf).
func AuthLinesSeen(res M, command, stream string) []string {
	if exitCodeSpeaks(res, command) {
		return nil
	}
	return Strings(Get(res, AuthSeen, stream))
}

// PlainLines are the lines of an output without colours and known secrets.
func PlainLines(text string) []string {
	return SplitLines(Hide(ansiCodes.ReplaceAllString(text, "")))
}

var (
	quotedText     = regexp.MustCompile(`'[^']*'|"(?:\\.|[^"\\])*"`)
	shellScript    = regexp.MustCompile(`\b(?:ba|da|z)?sh\s+-\w*c\s+(?:'([^']*)'|"((?:\\.|[^"\\])*)")`)
	shellComment   = regexp.MustCompile(`(^|\s)#[^\n]*`)
	localAnswer    = regexp.MustCompile(`\$\(\s*(cat|wc|pwd|date|basename|dirname|ls|stat|sed|head|tail|tr|sort|find|echo|printf)\b[^)]*\)`)
	refusesFailure = regexp.MustCompile(`\bif\s+!\s[^;\n]*[;\n]\s*then\b[^\x01]*?\bexit\s+[1-9]`)
	hidingSign     = regexp.MustCompile(`(^|[\s(;&|{])!\s|\|\|\s*(true|:|echo|printf|exit\s+0)(\s|[;)]|$)|\|\s*([efr]?grep|rg|jq|wc|awk)\b|(\btest|\[)\s[^;\n&|]*(\$\(|` + "`" + `)|\|\|\s*\{\s*(true|:|echo|printf)\b[^;}]*;?\s*\}|(\btest|\[)\s+\$\?\s+-(ne|gt)\s|\bcase\s[^;\n&|]*(\$\(|` + "`" + `)|=\$\([^;\n]*[;\n]\s*(test|\[)\s+-z\s|&&\s*exit\s+[1-9]|\bif\s+[^\s\[!;][^;\n]*[;\n]\s*then\b[^\x01]*?\bexit\s+[1-9]`)
	hidingEnd      = regexp.MustCompile(`[;\n]\s*(true|:|exit\s+0|echo\b[^;\n]*|printf\b[^;\n]*)\s*$`)
	stopsAtError   = regexp.MustCompile(`(^|[\n;])\s*set\s+-([a-z]*e|o\s+errexit)`)
)

// hidesExitCode reports whether a program in the shell command can fail and
// the command end with 0 all the same: "!", "|| true", a pipe into grep, an
// answer inside test, a last "echo". The Python CLI has the same rule.
// shortcut: read by signs, not as a shell does. What it does not see (a script
// that hides it inside, a program before the last one) is judged by the stored
// end of the output.
func hidesExitCode(command string) bool {
	command = strings.ReplaceAll(command, "\\\n", " ")
	for _, script := range shellScript.FindAllStringSubmatch(command, -1) {
		if hidesExitCode(script[1] + script[2]) {
			return true
		}
	}
	text := quotedText.ReplaceAllStringFunc(command, func(quoted string) string {
		if quoted[0] == '"' && (strings.Contains(quoted, "$(") || strings.Contains(quoted, "`")) {
			return " " + strings.Trim(quoted, `"`) + " "
		}
		return "q"
	})
	text = localAnswer.ReplaceAllString(shellComment.ReplaceAllString(text, "$1"), "q")
	text = refusesFailure.ReplaceAllString(shellElse.ReplaceAllString(text, "\x01"), "q")
	return hidingSign.MatchString(text) || hidingEnd.MatchString(text) && !stopsAtError.MatchString(text)
}

var shellElse = regexp.MustCompile(`\bel(se|if)\b`)

func authErrorsOf(res M, tests bool, streams ...string) []string {
	out := []string{}
	seen := Map(res[AuthSeen])
	delete(res, AuthSeen)
	for _, stream := range streams {
		lines := Strings(seen[stream])
		if len(lines) == 0 {
			lines = AuthErrorLines(Hide(ansiCodes.ReplaceAllString(Str(res[stream]), "")))
		}
		for _, line := range lines {
			if len(out) < 5 && !Contains(out, line) && !(tests && PassedTest.MatchString(line)) {
				out = append(out, line)
			}
		}
	}
	return out
}
