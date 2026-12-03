package smb

import (
	"crypto/sha256"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/hirochachacha/go-smb2"
)

// Client wraps go-smb2 session operations.
type Client struct {
	session *smb2.Session
	conn    net.Conn
}

// Config holds SMB connection parameters.
type Config struct {
	Username    string
	Password    string
	Domain      string
	Workstation string
	Port        int
	Timeout     time.Duration
}

// Entry represents a directory entry.
type Entry struct {
	Name    string
	IsDir   bool
	Size    int64
	ModTime time.Time
}

// Dial connects to an SMB share server and returns a Client.
func Dial(host string, cfg Config) (*Client, error) {
	hostPort := host
	if cfg.Port > 0 {
		hostPort = netHostPort(host, cfg.Port)
	}

	conn, err := net.DialTimeout("tcp", hostPort, cfg.Timeout)
	if err != nil {
		return nil, fmt.Errorf("smb dial %s: %w", hostPort, err)
	}

	dialer := &smb2.Dialer{
		Initiator: &smb2.NTLMInitiator{
			User:        cfg.Username,
			Password:    cfg.Password,
			Domain:      cfg.Domain,
			Workstation: cfg.Workstation,
		},
	}

	session, err := dialer.Dial(conn)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("smb session setup: %w", err)
	}

	slog.Info("smb session established", "host", host)
	return &Client{session: session, conn: conn}, nil
}

func netHostPort(host string, port int) string {
	if strings.Contains(host, ":") {
		return host
	}
	return fmt.Sprintf("%s:%d", host, port)
}

// Close closes the SMB session and underlying connection.
func (c *Client) Close() error {
	if c.session != nil {
		if err := c.session.Logoff(); err != nil {
			slog.Warn("smb logoff", "error", err)
		}
	}
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

// Mount opens a share for file operations.
func (c *Client) Mount(shareName string) (*smb2.Share, error) {
	share, err := c.session.Mount(shareName)
	if err != nil {
		return nil, fmt.Errorf("mount share %q: %w", shareName, err)
	}
	return share, nil
}

// ListDir lists entries in a directory on the share.
// NormalizePath converts a catalogue-relative path into the form expected by
// go-smb2. Catalogue paths are stored with a leading slash ("/Филмови/..."),
// but go-smb2 converts separators to backslashes and rejects a leading
// separator, so it must be stripped before any share operation.
func NormalizePath(p string) string {
	if p == "" {
		return "."
	}
	cleaned := strings.TrimPrefix(p, "/")
	if cleaned == "" {
		return "."
	}
	return cleaned
}

// ListDir lists a directory on the share.
func ListDir(share *smb2.Share, dirPath string) ([]Entry, error) {
	cleanPath := NormalizePath(dirPath)

	f, err := share.Open(cleanPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("open dir %q: %w", dirPath, err)
	}
	defer f.Close()

	dirInfo, err := f.Readdir(0)
	if err != nil {
		return nil, fmt.Errorf("read dir %q: %w", dirPath, err)
	}

	var entries []Entry
	for _, di := range dirInfo {
		entries = append(entries, Entry{
			Name:    di.Name(),
			IsDir:   di.IsDir(),
			Size:    di.Size(),
			ModTime: di.ModTime(),
		})
	}
	return entries, nil
}

// ReadFile reads a file from the share and returns its contents.
func ReadFile(share *smb2.Share, filePath string) ([]byte, error) {
	f, err := share.Open(NormalizePath(filePath))
	if err != nil {
		return nil, fmt.Errorf("open file %q: %w", filePath, err)
	}
	defer f.Close()

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read file %q: %w", filePath, err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("read file %q: file is empty", filePath)
	}
	return data, nil
}

// FileExists checks whether a file exists on the share.
func FileExists(share *smb2.Share, filePath string) (bool, error) {
	cleanPath := NormalizePath(filePath)
	f, err := share.Open(cleanPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("open file %q: %w", filePath, err)
	}
	f.Close()
	return true, nil
}

// HashFile computes a SHA256 hash of a file on the share.
func HashFile(share *smb2.Share, filePath string, h hash.Hash) (string, error) {
	f, err := share.Open(NormalizePath(filePath))
	if err != nil {
		return "", fmt.Errorf("open file %q: %w", filePath, err)
	}
	defer f.Close()

	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash file %q: %w", filePath, err)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// SHA256 returns a new SHA256 hash.
func SHA256() hash.Hash {
	return sha256.New()
}

// ParseShareURL parses an SMB URL into host, port, share, and path components.
func ParseShareURL(rawURL string) (host string, port int, share string, dir string, err error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", 0, "", "", fmt.Errorf("parse share url %q: %w", rawURL, err)
	}

	host = u.Hostname()
	portStr := u.Port()
	if portStr == "" {
		portStr = "445"
	}

	p := 445
	if _, err := fmt.Sscanf(portStr, "%d", &p); err != nil {
		p = 445
	}
	port = p

	parts := strings.SplitN(strings.TrimPrefix(u.Path, "/"), "/", 2)
	share = parts[0]
	if len(parts) > 1 {
		dir = parts[1]
	}

	return host, port, share, dir, nil
}

// JoinURL builds an SMB URL from components.
func JoinURL(host string, port int, share, dir, file string) string {
	u := url.URL{
		Scheme: "smb",
		Host:   netHostPort(host, port),
		Path:   path.Join("/", share, dir, file),
	}
	return u.String()
}

var _ = io.Copy // ensure io used
