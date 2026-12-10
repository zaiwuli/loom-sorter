package cd2

import (
	"fmt"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

// wireMessage is implemented by all CloudDrive2 protobuf request/response structs.
type wireMessage interface {
	marshalWire() []byte
	unmarshalWire([]byte) error
}

// wireCodec implements google.golang.org/grpc/encoding.Codec using standard protobuf wire format
// with content-subtype "proto" (so gRPC sends "content-type: application/grpc").
type wireCodec struct{}

func (wireCodec) Name() string { return "proto" }

func (wireCodec) Marshal(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	m, ok := v.(wireMessage)
	if !ok {
		return nil, fmt.Errorf("cd2 codec: unsupported marshal type %T", v)
	}
	return m.marshalWire(), nil
}

func (wireCodec) Unmarshal(data []byte, v any) error {
	if v == nil || len(data) == 0 {
		return nil
	}
	m, ok := v.(wireMessage)
	if !ok {
		return fmt.Errorf("cd2 codec: unsupported unmarshal type %T", v)
	}
	return m.unmarshalWire(data)
}

type emptyMsg struct{}

func (emptyMsg) marshalWire() []byte      { return nil }
func (*emptyMsg) unmarshalWire([]byte) error { return nil }

// SystemInfo mirrors clouddrive.CloudDriveSystemInfo.
type SystemInfo struct {
	IsLogin       bool   `json:"is_login"`
	UserName      string `json:"user_name"`
	FullUserName  string `json:"full_user_name,omitempty"`
	SystemReady   bool   `json:"system_ready"`
	SystemMessage string `json:"system_message,omitempty"`
	HasError      bool   `json:"has_error,omitempty"`
}

func (s SystemInfo) marshalWire() []byte {
	var b []byte
	if s.IsLogin {
		b = protowire.AppendTag(b, 1, protowire.VarintType)
		b = protowire.AppendVarint(b, 1)
	}
	if s.UserName != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, s.UserName)
	}
	if s.SystemReady {
		b = protowire.AppendTag(b, 3, protowire.VarintType)
		b = protowire.AppendVarint(b, 1)
	}
	if s.SystemMessage != "" {
		b = protowire.AppendTag(b, 4, protowire.BytesType)
		b = protowire.AppendString(b, s.SystemMessage)
	}
	if s.HasError {
		b = protowire.AppendTag(b, 5, protowire.VarintType)
		b = protowire.AppendVarint(b, 1)
	}
	if s.FullUserName != "" {
		b = protowire.AppendTag(b, 10, protowire.BytesType)
		b = protowire.AppendString(b, s.FullUserName)
	}
	return b
}

func (s *SystemInfo) unmarshalWire(b []byte) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			s.IsLogin = v != 0
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			s.UserName = v
			b = b[m:]
		case 3:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			s.SystemReady = v != 0
			b = b[m:]
		case 4:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			s.SystemMessage = v
			b = b[m:]
		case 5:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			s.HasError = v != 0
			b = b[m:]
		case 10:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			s.FullUserName = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

// GetTokenRequest mirrors clouddrive.GetTokenRequest.
type GetTokenRequest struct {
	UserName string
	Password string
	TOTPCode string
}

func (r GetTokenRequest) marshalWire() []byte {
	var b []byte
	if r.UserName != "" {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, r.UserName)
	}
	if r.Password != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, r.Password)
	}
	if r.TOTPCode != "" {
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendString(b, r.TOTPCode)
	}
	return b
}

func (r *GetTokenRequest) unmarshalWire(b []byte) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.UserName = v
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Password = v
			b = b[m:]
		case 3:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.TOTPCode = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

// JWTToken mirrors clouddrive.JWTToken.
type JWTToken struct {
	Success      bool
	ErrorMessage string
	Token        string
	Expiration   time.Time
}

func (t JWTToken) marshalWire() []byte {
	var b []byte
	if t.Success {
		b = protowire.AppendTag(b, 1, protowire.VarintType)
		b = protowire.AppendVarint(b, 1)
	}
	if t.ErrorMessage != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, t.ErrorMessage)
	}
	if t.Token != "" {
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendString(b, t.Token)
	}
	if !t.Expiration.IsZero() {
		ts := marshalTimestamp(t.Expiration)
		b = protowire.AppendTag(b, 4, protowire.BytesType)
		b = protowire.AppendBytes(b, ts)
	}
	return b
}

func (t *JWTToken) unmarshalWire(b []byte) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			t.Success = v != 0
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			t.ErrorMessage = v
			b = b[m:]
		case 3:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			t.Token = v
			b = b[m:]
		case 4:
			raw, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			if ts, err := unmarshalTimestamp(raw); err == nil {
				t.Expiration = ts
			}
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

// ListSubFileRequest mirrors clouddrive.ListSubFileRequest.
type ListSubFileRequest struct {
	Path         string
	ForceRefresh bool
	CheckExpires bool
}

func (r ListSubFileRequest) marshalWire() []byte {
	var b []byte
	if r.Path != "" {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, r.Path)
	}
	if r.ForceRefresh {
		b = protowire.AppendTag(b, 2, protowire.VarintType)
		b = protowire.AppendVarint(b, 1)
	}
	if r.CheckExpires {
		b = protowire.AppendTag(b, 3, protowire.VarintType)
		b = protowire.AppendVarint(b, 1)
	}
	return b
}

func (r *ListSubFileRequest) unmarshalWire(b []byte) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Path = v
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.ForceRefresh = v != 0
			b = b[m:]
		case 3:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.CheckExpires = v != 0
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

// HashType enum values from clouddrive.CloudDriveFile.HashType.
const (
	HashTypeUnknown    uint32 = 0
	HashTypeMD5        uint32 = 1
	HashTypeSHA1       uint32 = 2
	HashTypePikPakSHA1 uint32 = 3
)

// CloudFile mirrors clouddrive.CloudDriveFile (subset needed for browsing, metadata & SHA1).
type CloudFile struct {
	ID           string
	Name         string
	FullPathName string
	Size         int64
	FileType     int32 // 0=Directory, 1=File, 2=Other
	WriteTime    time.Time
	IsDirectory  bool
	ReadOnly     bool
	FileHashes   map[uint32]string
}

func (f CloudFile) SHA1() string {
	if f.FileHashes == nil {
		return ""
	}
	return f.FileHashes[HashTypeSHA1]
}

func (f CloudFile) marshalWire() []byte {
	var b []byte
	if f.ID != "" {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, f.ID)
	}
	if f.Name != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, f.Name)
	}
	if f.FullPathName != "" {
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendString(b, f.FullPathName)
	}
	if f.Size != 0 {
		b = protowire.AppendTag(b, 4, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(f.Size))
	}
	if f.FileType != 0 {
		b = protowire.AppendTag(b, 5, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(f.FileType))
	}
	if !f.WriteTime.IsZero() {
		ts := marshalTimestamp(f.WriteTime)
		b = protowire.AppendTag(b, 7, protowire.BytesType)
		b = protowire.AppendBytes(b, ts)
	}
	if f.IsDirectory {
		b = protowire.AppendTag(b, 30, protowire.VarintType)
		b = protowire.AppendVarint(b, 1)
	}
	for k, v := range f.FileHashes {
		var entry []byte
		entry = protowire.AppendTag(entry, 1, protowire.VarintType)
		entry = protowire.AppendVarint(entry, uint64(k))
		entry = protowire.AppendTag(entry, 2, protowire.BytesType)
		entry = protowire.AppendString(entry, v)
		b = protowire.AppendTag(b, 70, protowire.BytesType)
		b = protowire.AppendBytes(b, entry)
	}
	if f.ReadOnly {
		b = protowire.AppendTag(b, 80, protowire.VarintType)
		b = protowire.AppendVarint(b, 1)
	}
	return b
}

func (f *CloudFile) unmarshalWire(b []byte) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			f.ID = v
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			f.Name = v
			b = b[m:]
		case 3:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			f.FullPathName = v
			b = b[m:]
		case 4:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			f.Size = int64(v)
			b = b[m:]
		case 5:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			f.FileType = int32(v)
			b = b[m:]
		case 7:
			raw, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			if ts, err := unmarshalTimestamp(raw); err == nil {
				f.WriteTime = ts
			}
			b = b[m:]
		case 30:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			f.IsDirectory = v != 0
			b = b[m:]
		case 70:
			raw, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			k, val, err := unmarshalHashMapEntry(raw)
			if err == nil {
				if f.FileHashes == nil {
					f.FileHashes = make(map[uint32]string)
				}
				f.FileHashes[k] = val
			}
			b = b[m:]
		case 80:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			f.ReadOnly = v != 0
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

// SubFilesReply mirrors clouddrive.SubFilesReply.
type SubFilesReply struct {
	SubFiles []CloudFile
}

func (r SubFilesReply) marshalWire() []byte {
	var b []byte
	for _, f := range r.SubFiles {
		raw := f.marshalWire()
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendBytes(b, raw)
	}
	return b
}

func (r *SubFilesReply) unmarshalWire(b []byte) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		if num == 1 {
			raw, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			var cf CloudFile
			if err := cf.unmarshalWire(raw); err != nil {
				return err
			}
			r.SubFiles = append(r.SubFiles, cf)
			b = b[m:]
		} else {
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

// FindFileByPathRequest mirrors clouddrive.FindFileByPathRequest.
type FindFileByPathRequest struct {
	ParentPath string
	Path       string
}

func (r FindFileByPathRequest) marshalWire() []byte {
	var b []byte
	if r.ParentPath != "" {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, r.ParentPath)
	}
	if r.Path != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, r.Path)
	}
	return b
}

func (r *FindFileByPathRequest) unmarshalWire(b []byte) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.ParentPath = v
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Path = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

// CreateFolderRequest mirrors clouddrive.CreateFolderRequest.
type CreateFolderRequest struct {
	ParentPath string
	FolderName string
}

func (r CreateFolderRequest) marshalWire() []byte {
	var b []byte
	if r.ParentPath != "" {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, r.ParentPath)
	}
	if r.FolderName != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, r.FolderName)
	}
	return b
}

func (r *CreateFolderRequest) unmarshalWire(b []byte) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.ParentPath = v
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.FolderName = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

// FileOperationResult mirrors clouddrive.FileOperationResult.
type FileOperationResult struct {
	Success         bool
	ErrorMessage    string
	ResultFilePaths []string
}

func (r FileOperationResult) marshalWire() []byte {
	var b []byte
	if r.Success {
		b = protowire.AppendTag(b, 1, protowire.VarintType)
		b = protowire.AppendVarint(b, 1)
	}
	if r.ErrorMessage != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, r.ErrorMessage)
	}
	for _, p := range r.ResultFilePaths {
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendString(b, p)
	}
	return b
}

func (r *FileOperationResult) unmarshalWire(b []byte) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Success = v != 0
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.ErrorMessage = v
			b = b[m:]
		case 3:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.ResultFilePaths = append(r.ResultFilePaths, v)
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

// CreateFolderResult mirrors clouddrive.CreateFolderResult.
type CreateFolderResult struct {
	FolderCreated CloudFile
	Result        FileOperationResult
}

func (r CreateFolderResult) marshalWire() []byte {
	var b []byte
	if f := r.FolderCreated.marshalWire(); len(f) > 0 {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendBytes(b, f)
	}
	if res := r.Result.marshalWire(); len(res) > 0 {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendBytes(b, res)
	}
	return b
}

func (r *CreateFolderResult) unmarshalWire(b []byte) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			raw, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			if err := r.FolderCreated.unmarshalWire(raw); err != nil {
				return err
			}
			b = b[m:]
		case 2:
			raw, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			if err := r.Result.unmarshalWire(raw); err != nil {
				return err
			}
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

// RenameFileRequest mirrors clouddrive.RenameFileRequest.
type RenameFileRequest struct {
	TheFilePath string
	NewName     string
}

func (r RenameFileRequest) marshalWire() []byte {
	var b []byte
	if r.TheFilePath != "" {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, r.TheFilePath)
	}
	if r.NewName != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, r.NewName)
	}
	return b
}

func (r *RenameFileRequest) unmarshalWire(b []byte) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.TheFilePath = v
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.NewName = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

// ConflictPolicy values for MoveFileRequest.
const (
	ConflictOverwrite uint32 = 0
	ConflictRename    uint32 = 1
	ConflictSkip      uint32 = 2
)

// MoveFileRequest mirrors clouddrive.MoveFileRequest.
type MoveFileRequest struct {
	TheFilePaths   []string
	DestPath       string
	ConflictPolicy *uint32
}

func (r MoveFileRequest) marshalWire() []byte {
	var b []byte
	for _, p := range r.TheFilePaths {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, p)
	}
	if r.DestPath != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, r.DestPath)
	}
	if r.ConflictPolicy != nil {
		b = protowire.AppendTag(b, 3, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(*r.ConflictPolicy))
	}
	return b
}

func (r *MoveFileRequest) unmarshalWire(b []byte) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.TheFilePaths = append(r.TheFilePaths, v)
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.DestPath = v
			b = b[m:]
		case 3:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			cp := uint32(v)
			r.ConflictPolicy = &cp
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

// FileRequest mirrors clouddrive.FileRequest.
type FileRequest struct {
	Path         string
	ForceRefresh bool
}

func (r FileRequest) marshalWire() []byte {
	var b []byte
	if r.Path != "" {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, r.Path)
	}
	if r.ForceRefresh {
		b = protowire.AppendTag(b, 2, protowire.VarintType)
		b = protowire.AppendVarint(b, 1)
	}
	return b
}

func (r *FileRequest) unmarshalWire(b []byte) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Path = v
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.ForceRefresh = v != 0
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

func marshalTimestamp(t time.Time) []byte {
	var b []byte
	sec := t.Unix()
	if sec != 0 {
		b = protowire.AppendTag(b, 1, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(sec))
	}
	if ns := t.Nanosecond(); ns != 0 {
		b = protowire.AppendTag(b, 2, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(ns))
	}
	return b
}

func unmarshalTimestamp(b []byte) (time.Time, error) {
	var sec int64
	var ns int64
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return time.Time{}, protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return time.Time{}, protowire.ParseError(m)
			}
			sec = int64(v)
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return time.Time{}, protowire.ParseError(m)
			}
			ns = int64(v)
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return time.Time{}, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return time.Unix(sec, ns).UTC(), nil
}

func unmarshalHashMapEntry(b []byte) (uint32, string, error) {
	var key uint32
	var val string
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return 0, "", protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return 0, "", protowire.ParseError(m)
			}
			key = uint32(v)
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return 0, "", protowire.ParseError(m)
			}
			val = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return 0, "", protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return key, val, nil
}
