package cd2

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type mockCD2Server struct {
	files        map[string][]CloudFile
	createdDirs  []string
	moved        []MoveFileRequest
	renamed      []RenameFileRequest
	deleted      []string
	forceRefresh []bool
}

func startMockCD2GRPC(t *testing.T, srv *mockCD2Server) (string, func()) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer(grpc.ForceServerCodec(wireCodec{}))
	checkAuth := func(ctx context.Context) error {
		md, _ := metadata.FromIncomingContext(ctx)
		vals := md.Get("authorization")
		if len(vals) == 0 || vals[0] != "Bearer test-jwt-token" {
			return status.Error(codes.Unauthenticated, "missing or invalid token")
		}
		return nil
	}
	sd := &grpc.ServiceDesc{
		ServiceName: "clouddrive.CloudDriveFileSrv",
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{
			{
				MethodName: "GetSystemInfo",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					var req emptyMsg
					_ = dec(&req)
					return &SystemInfo{IsLogin: true, UserName: "demo@example.com", SystemReady: true}, nil
				},
			},
			{
				MethodName: "GetToken",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					var req GetTokenRequest
					if err := dec(&req); err != nil {
						return nil, err
					}
					if req.UserName != "admin" || req.Password != "secret" {
						return &JWTToken{Success: false, ErrorMessage: "bad credentials"}, nil
					}
					return &JWTToken{Success: true, Token: "test-jwt-token", Expiration: time.Now().Add(time.Hour)}, nil
				},
			},
			{
				MethodName: "FindFileByPath",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					if err := checkAuth(ctx); err != nil {
						return nil, err
					}
					var req FindFileByPathRequest
					if err := dec(&req); err != nil {
						return nil, err
					}
					for _, list := range srv.files {
						for _, f := range list {
							if f.FullPathName == req.Path {
								cp := f
								return &cp, nil
							}
						}
					}
					return nil, status.Error(codes.NotFound, "not found")
				},
			},
			{
				MethodName: "CreateFolder",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					if err := checkAuth(ctx); err != nil {
						return nil, err
					}
					var req CreateFolderRequest
					if err := dec(&req); err != nil {
						return nil, err
					}
					full := strings.TrimRight(req.ParentPath, "/") + "/" + req.FolderName
					srv.createdDirs = append(srv.createdDirs, full)
					cf := CloudFile{ID: "dir-" + req.FolderName, Name: req.FolderName, FullPathName: full, IsDirectory: true, FileType: 0}
					srv.files[req.ParentPath] = append(srv.files[req.ParentPath], cf)
					return &CreateFolderResult{FolderCreated: cf, Result: FileOperationResult{Success: true}}, nil
				},
			},
			{
				MethodName: "MoveFile",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					if err := checkAuth(ctx); err != nil {
						return nil, err
					}
					var req MoveFileRequest
					if err := dec(&req); err != nil {
						return nil, err
					}
					srv.moved = append(srv.moved, req)
					return &FileOperationResult{Success: true}, nil
				},
			},
			{
				MethodName: "RenameFile",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					if err := checkAuth(ctx); err != nil {
						return nil, err
					}
					var req RenameFileRequest
					if err := dec(&req); err != nil {
						return nil, err
					}
					srv.renamed = append(srv.renamed, req)
					return &FileOperationResult{Success: true}, nil
				},
			},
			{
				MethodName: "DeleteFile",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					if err := checkAuth(ctx); err != nil {
						return nil, err
					}
					var req FileRequest
					if err := dec(&req); err != nil {
						return nil, err
					}
					srv.deleted = append(srv.deleted, req.Path)
					return &FileOperationResult{Success: true}, nil
				},
			},
		},
		Streams: []grpc.StreamDesc{
			{
				StreamName:    "GetSubFiles",
				ServerStreams: true,
				Handler: func(_ any, stream grpc.ServerStream) error {
					if err := checkAuth(stream.Context()); err != nil {
						return err
					}
					var req ListSubFileRequest
					if err := stream.RecvMsg(&req); err != nil {
						return err
					}
					srv.forceRefresh = append(srv.forceRefresh, req.ForceRefresh)
					list := srv.files[req.Path]
					return stream.SendMsg(&SubFilesReply{SubFiles: list})
				},
			},
		},
	}
	gs.RegisterService(sd, struct{}{})
	go func() { _ = gs.Serve(lis) }()
	return "http://" + lis.Addr().String(), func() { gs.Stop() }
}

func TestCD2ClientWireAndOperations(t *testing.T) {
	mock := &mockCD2Server{
		files: map[string][]CloudFile{
			"/115": {
				{
					ID:           "f1",
					Name:         "2026-05-01 Demo.mp4",
					FullPathName: "/115/2026-05-01 Demo.mp4",
					Size:         123456,
					FileType:     1,
					WriteTime:    time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC),
					FileHashes:   map[uint32]string{HashTypeSHA1: "ABCDEF0123456789"},
				},
			},
		},
	}
	addr, stop := startMockCD2GRPC(t, mock)
	defer stop()

	cli, err := NewClient(Config{
		Address:       addr,
		Username:      "admin",
		Password:      "secret",
		MinIntervalMs: 1,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer cli.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	info, err := cli.GetSystemInfo(ctx)
	if err != nil || !info.IsLogin || !info.SystemReady {
		t.Fatalf("GetSystemInfo failed: %+v err=%v", info, err)
	}

	files, err := cli.GetSubFiles(ctx, "/115", false)
	if err != nil {
		t.Fatalf("GetSubFiles: %v", err)
	}
	if len(files) != 1 || files[0].SHA1() != "ABCDEF0123456789" || files[0].Size != 123456 {
		t.Fatalf("unexpected files: %+v", files)
	}
	if len(mock.forceRefresh) != 1 || mock.forceRefresh[0] {
		t.Fatalf("expected forceRefresh=false, got %+v", mock.forceRefresh)
	}

	if _, err := cli.CreateFolder(ctx, "/115", "Organized"); err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	if _, err := cli.MoveFile(ctx, []string{"/115/2026-05-01 Demo.mp4"}, "/115/Organized", ConflictSkip); err != nil {
		t.Fatalf("MoveFile: %v", err)
	}
	if _, err := cli.RenameFile(ctx, "/115/Organized/2026-05-01 Demo.mp4", "Demo_clean.mp4"); err != nil {
		t.Fatalf("RenameFile: %v", err)
	}
	if len(mock.createdDirs) != 1 || len(mock.moved) != 1 || len(mock.renamed) != 1 {
		t.Fatalf("expected create/move/rename recorded: created=%v moved=%v renamed=%v", mock.createdDirs, mock.moved, mock.renamed)
	}
}
