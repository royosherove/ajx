package util

import (
	"net/url"
	"strings"
)

// ProxyUnread says that a proxy's address cannot be read. It names the
// variable only: net/url's own error repeats the address, its password too.
type ProxyUnread struct{ Variable string }

func (e ProxyUnread) Error() string {
	return "the proxy address in " + e.Variable + " cannot be read; write it as http://user:password@host:port, and " +
		"percent-encode each character of the user name and password that is not a letter, a digit or one of - . _ ~"
}

// ReadProxy passes on the proxy address that was parsed from a variable. An
// "@" behind the host means that a / ? or # of the password ended the sign-in
// early: what stands as the host is a piece of the sign-in then. A host "http:"
// comes from an address with one slash, or one that was parsed after "http://".
func ReadProxy(variable string, proxy *url.URL, err error) (*url.URL, error) {
	if err != nil || proxy != nil && (proxy.Host == "" || proxy.Host == "http:" || proxy.Host == "https:" ||
		strings.Contains(proxy.Opaque+proxy.EscapedPath()+proxy.RawQuery+proxy.EscapedFragment(), "@")) {
		return nil, ProxyUnread{variable}
	}
	return proxy, nil
}
