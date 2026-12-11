package cd2

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const servicePrefix = "/clouddrive.CloudDriveFileSrv/"

// Config defines connection & pacing parameters for a CloudDrive2 gRPC server.
type Config struct {
	Address       string // e.g. "http://192.168.1.10:19798" or "clouddrive2:19798"
	Username      string
	Password      string
	APIToken      string // Optional direct JWT/API token (bypasses GetToken login)
	MinIntervalMs int    // Write pacing minimum interval in ms (default 350)
}

// Client communicates with CloudDrive2 over native gRPC HTTP/2 using the official clouddrive.proto wire schema.
type Client struct {
	cfg         Config
	conn        *grpc.ClientConn
	minInterval time.Duration

	tokenMu     sync.Mutex
	cachedToken string
	tokenExp    time.Time

	paceMu   sync.Mutex
	nextSlot time.Time
}

// NewClient opens a gRPC client connection to CloudDrive2.
func NewClient(cfg Config) (*Client, error) {
	target, useTLS, err := parseTarget(cfg.Address)
	if err != nil {
		return nil, err
	}
	var transportOpt grpc.DialOption
	if useTLS {
		transportOpt = grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12}))
	} else {
		transportOpt = grpc.WithTransportCredentials(insecure.NewCredentials())
	}
	conn, err := grpc.NewClient(
		target,
		transportOpt,
		grpc.WithDefaultCallOptions(
			grpc.ForceCodec(wireCodec{}),
			grpc.MaxCallRecvMsgSize(32*1024*1024),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("cd2 grpc dial failed: %w", err)
	}
	interval := time.Duration(cfg.MinIntervalMs) * time.Millisecond
	if interval <= 0 {
		interval = 350 * time.Millisecond
	}
	c := &Client{
		cfg:         cfg,
		conn:        conn,
		minInterval: interval,
	}
	if tok := normalizeAPIToken(cfg.APIToken); tok != "" {
		c.cachedToken = tok
	}
	return c, nil
}

// Close closes the underlying gRPC connection.
func (c *Client) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func parseTarget(raw string) (target string, useTLS bool, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false, errors.New("CD2_ADDRESS_REQUIRED")
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", false, fmt.Errorf("INVALID_CD2_ADDRESS: %w", err)
		}
		if u.Host == "" {
			return "", false, errors.New("INVALID_CD2_ADDRESS: missing host")
		}
		host := u.Host
		if !strings.Contains(host, ":") {
			if u.Scheme == "https" {
				host += ":443"
			} else {
				host += ":19798"
			}
		}
		return host, u.Scheme == "https", nil
	}
	if !strings.Contains(s, ":") {
		s += ":19798"
	}
	return s, false, nil
}

func (c *Client) paceWrite(ctx context.Context) error {
	if c.minInterval <= 0 {
		return nil
	}
	for {
		c.paceMu.Lock()
		now := time.Now()
		if now.Before(c.nextSlot) {
			wait := time.Until(c.nextSlot)
			c.paceMu.Unlock()
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
			continue
		}
		c.nextSlot = now.Add(c.minInterval)
		c.paceMu.Unlock()
		return nil
	}
}

func (c *Client) ensureToken(ctx context.Context, forceRefresh bool) (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()

	if static := normalizeAPIToken(c.cfg.APIToken); static != "" {
		return static, nil
	}
	if !forceRefresh && c.cachedToken != "" && (c.tokenExp.IsZero() || time.Now().Add(2*time.Minute).Before(c.tokenExp)) {
		return c.cachedToken, nil
	}
	if strings.TrimSpace(c.cfg.Username) == "" {
		// Allow unauthenticated CD2 instances if neither API token nor credentials were supplied.
		return "", nil
	}
	req := &GetTokenRequest{
		UserName: strings.TrimSpace(c.cfg.Username),
		Password: c.cfg.Password,
	}
	var resp JWTToken
	if err := c.conn.Invoke(ctx, servicePrefix+"GetToken", req, &resp); err != nil {
		return "", fmt.Errorf("CD2_AUTH_ERROR: %w", err)
	}
	if !resp.Success || strings.TrimSpace(resp.Token) == "" {
		msg := strings.TrimSpace(resp.ErrorMessage)
		if msg == "" {
			msg = "authentication failed"
		}
		return "", fmt.Errorf("CD2_AUTH_FAILED: %s", msg)
	}
	c.cachedToken = strings.TrimSpace(resp.Token)
	c.tokenExp = resp.Expiration
	return c.cachedToken, nil
}

func normalizeAPIToken(raw string) string {
	tok := strings.TrimSpace(raw)
	if len(tok) > 7 && strings.EqualFold(tok[:7], "Bearer ") {
		return strings.TrimSpace(tok[7:])
	}
	return tok
}

func (c *Client) authCtx(ctx context.Context, forceRefresh bool) (context.Context, error) {
	tok, err := c.ensureToken(ctx, forceRefresh)
	if err != nil {
		return ctx, err
	}
	if tok == "" {
		return ctx, nil
	}
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+tok), nil
}

func (c *Client) invokeAuth(ctx context.Context, method string, req, resp wireMessage) error {
	ac, err := c.authCtx(ctx, false)
	if err != nil {
		return err
	}
	err = c.conn.Invoke(ac, servicePrefix+method, req, resp)
	if err != nil && isUnauthenticated(err) && strings.TrimSpace(c.cfg.APIToken) == "" && strings.TrimSpace(c.cfg.Username) != "" {
		ac, authErr := c.authCtx(ctx, true)
		if authErr != nil {
			return authErr
		}
		err = c.conn.Invoke(ac, servicePrefix+method, req, resp)
	}
	return err
}

func isUnauthenticated(err error) bool {
	if err == nil {
		return false
	}
	st, ok := status.FromError(err)
	return ok && st.Code() == codes.Unauthenticated
}

// GetSystemInfo queries CD2 server login & readiness status.
func (c *Client) GetSystemInfo(ctx context.Context) (SystemInfo, error) {
	var resp SystemInfo
	if err := c.conn.Invoke(ctx, servicePrefix+"GetSystemInfo", &emptyMsg{}, &resp); err != nil {
		return SystemInfo{}, fmt.Errorf("CD2_SYSTEM_INFO_ERROR: %w", err)
	}
	return resp, nil
}

// GetSubFiles streams all direct children of dirPath. When forceRefresh is false (default),
// CD2 serves results from its local directory cache with zero upstream 115 API calls.
func (c *Client) GetSubFiles(ctx context.Context, dirPath string, forceRefresh bool) ([]CloudFile, error) {
	runOnce := func(refreshToken bool) ([]CloudFile, error) {
		ac, err := c.authCtx(ctx, refreshToken)
		if err != nil {
			return nil, err
		}
		desc := &grpc.StreamDesc{
			StreamName:    "GetSubFiles",
			ServerStreams: true,
		}
		stream, err := c.conn.NewStream(ac, desc, servicePrefix+"GetSubFiles")
		if err != nil {
			return nil, err
		}
		req := &ListSubFileRequest{
			Path:         normalizeCD2Path(dirPath),
			ForceRefresh: forceRefresh,
		}
		if err := stream.SendMsg(req); err != nil {
			return nil, err
		}
		if err := stream.CloseSend(); err != nil {
			return nil, err
		}
		var out []CloudFile
		for {
			var reply SubFilesReply
			err := stream.RecvMsg(&reply)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, err
			}
			out = append(out, reply.SubFiles...)
		}
		return out, nil
	}

	files, err := runOnce(false)
	if err != nil && isUnauthenticated(err) && strings.TrimSpace(c.cfg.APIToken) == "" && strings.TrimSpace(c.cfg.Username) != "" {
		files, err = runOnce(true)
	}
	if err != nil {
		return nil, fmt.Errorf("CD2_LIST_ERROR: %w", err)
	}
	return files, nil
}

// FindFileByPath looks up a single file or directory by path.
func (c *Client) FindFileByPath(ctx context.Context, parentPath, filePath string) (CloudFile, bool, error) {
	req := &FindFileByPathRequest{
		ParentPath: parentPath,
		Path:       filePath,
	}
	var resp CloudFile
	if err := c.invokeAuth(ctx, "FindFileByPath", req, &resp); err != nil {
		if st, ok := status.FromError(err); ok && st.Code() == codes.NotFound {
			return CloudFile{}, false, nil
		}
		return CloudFile{}, false, fmt.Errorf("CD2_STAT_ERROR: %w", err)
	}
	if resp.FullPathName == "" && resp.Name == "" && resp.ID == "" {
		return CloudFile{}, false, nil
	}
	return resp, true, nil
}

// CreateFolder creates a subfolder under parentPath (paced to protect upstream cloud rate limits).
func (c *Client) CreateFolder(ctx context.Context, parentPath, folderName string) (CreateFolderResult, error) {
	if err := c.paceWrite(ctx); err != nil {
		return CreateFolderResult{}, err
	}
	req := &CreateFolderRequest{
		ParentPath: normalizeCD2Path(parentPath),
		FolderName: folderName,
	}
	var resp CreateFolderResult
	if err := c.invokeAuth(ctx, "CreateFolder", req, &resp); err != nil {
		return CreateFolderResult{}, fmt.Errorf("CD2_MKDIR_ERROR: %w", err)
	}
	if !resp.Result.Success && resp.FolderCreated.FullPathName == "" {
		msg := strings.TrimSpace(resp.Result.ErrorMessage)
		if msg == "" {
			msg = "create folder failed"
		}
		return resp, fmt.Errorf("CD2_MKDIR_FAILED: %s", msg)
	}
	return resp, nil
}

// MoveFile moves one or more files/dirs to destDir in-cloud (never downloads/reuploads).
func (c *Client) MoveFile(ctx context.Context, srcPaths []string, destDir string, policy uint32) (FileOperationResult, error) {
	if err := c.paceWrite(ctx); err != nil {
		return FileOperationResult{}, err
	}
	req := &MoveFileRequest{
		TheFilePaths:   srcPaths,
		DestPath:       normalizeCD2Path(destDir),
		ConflictPolicy: &policy,
	}
	var resp FileOperationResult
	if err := c.invokeAuth(ctx, "MoveFile", req, &resp); err != nil {
		return FileOperationResult{}, fmt.Errorf("CD2_MOVE_ERROR: %w", err)
	}
	if !resp.Success {
		msg := strings.TrimSpace(resp.ErrorMessage)
		if msg == "" {
			msg = "move file failed"
		}
		return resp, fmt.Errorf("CD2_MOVE_FAILED: %s", msg)
	}
	return resp, nil
}

// RenameFile renames a file or directory in-place in-cloud.
func (c *Client) RenameFile(ctx context.Context, filePath, newName string) (FileOperationResult, error) {
	if err := c.paceWrite(ctx); err != nil {
		return FileOperationResult{}, err
	}
	req := &RenameFileRequest{
		TheFilePath: normalizeCD2Path(filePath),
		NewName:     newName,
	}
	var resp FileOperationResult
	if err := c.invokeAuth(ctx, "RenameFile", req, &resp); err != nil {
		return FileOperationResult{}, fmt.Errorf("CD2_RENAME_ERROR: %w", err)
	}
	if !resp.Success {
		msg := strings.TrimSpace(resp.ErrorMessage)
		if msg == "" {
			msg = "rename file failed"
		}
		return resp, fmt.Errorf("CD2_RENAME_FAILED: %s", msg)
	}
	return resp, nil
}

// DeleteFile deletes a file or empty directory (moves to cloud recycle bin where supported).
func (c *Client) DeleteFile(ctx context.Context, filePath string) (FileOperationResult, error) {
	if err := c.paceWrite(ctx); err != nil {
		return FileOperationResult{}, err
	}
	req := &FileRequest{Path: normalizeCD2Path(filePath)}
	var resp FileOperationResult
	if err := c.invokeAuth(ctx, "DeleteFile", req, &resp); err != nil {
		return FileOperationResult{}, fmt.Errorf("CD2_DELETE_ERROR: %w", err)
	}
	if !resp.Success {
		msg := strings.TrimSpace(resp.ErrorMessage)
		if msg == "" {
			msg = "delete file failed"
		}
		return resp, fmt.Errorf("CD2_DELETE_FAILED: %s", msg)
	}
	return resp, nil
}

// DeleteFilePermanently permanently deletes a file or directory (used only by explicit purge plans).
func (c *Client) DeleteFilePermanently(ctx context.Context, filePath string) (FileOperationResult, error) {
	if err := c.paceWrite(ctx); err != nil {
		return FileOperationResult{}, err
	}
	req := &FileRequest{Path: normalizeCD2Path(filePath)}
	var resp FileOperationResult
	if err := c.invokeAuth(ctx, "DeleteFilePermanently", req, &resp); err != nil {
		return FileOperationResult{}, fmt.Errorf("CD2_PURGE_ERROR: %w", err)
	}
	if !resp.Success {
		msg := strings.TrimSpace(resp.ErrorMessage)
		if msg == "" {
			msg = "permanent delete failed"
		}
		return resp, fmt.Errorf("CD2_PURGE_FAILED: %s", msg)
	}
	return resp, nil
}

func normalizeCD2Path(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	return p
}
