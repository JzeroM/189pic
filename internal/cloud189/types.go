package cloud189

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"strings"
	"time"
)

// String tolerates numeric or string IDs in 189 API responses.
type String string

func (s *String) UnmarshalJSON(b []byte) error {
	*s = String(strings.Trim(string(b), `"`))
	return nil
}

func (s *String) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	var v string
	if err := d.DecodeElement(&v, &start); err != nil {
		return err
	}
	*s = String(v)
	return nil
}

// Time parses the several date formats returned by 189.
type Time time.Time

func (t *Time) UnmarshalJSON(b []byte) error {
	s := strings.ReplaceAll(strings.Trim(string(b), `"`), "\u202f", " ")
	return t.parse(s)
}

func (t *Time) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	var s string
	if err := d.DecodeElement(&s, &start); err != nil {
		return err
	}
	return t.parse(s)
}

func (t *Time) parse(s string) error {
	s = strings.TrimSpace(s)
	if s == "" || s == "null" {
		return nil
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05 -07",
		"Jan 2, 2006 15:04:05 PM -07",
		"Jan 2, 2006, 3:04:05 PM -07",
	} {
		if v, err := time.ParseInLocation(layout, s+" +08", time.Local); err == nil {
			*t = Time(v)
			return nil
		}
	}
	return nil
}

// File is an 189 cloud file.
type File struct {
	ID       String `json:"id"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	MD5      string `json:"md5"`
	ParentID string `json:"-"`

	LastOpTime Time `json:"lastOpTime"`
	CreateDate Time `json:"createDate"`
}

func (f *File) IsDir() bool { return false }

// Folder is an 189 cloud folder.
type Folder struct {
	ID       String `json:"id"`
	ParentID int64  `json:"parentId"`
	Name     string `json:"name"`

	LastOpTime Time `json:"lastOpTime"`
	CreateDate Time `json:"createDate"`
}

func (f *Folder) IsDir() bool { return true }

// Entry is either a folder or a file.
type Entry struct {
	ID      string
	Name    string
	Size    int64
	IsDir   bool
	ModTime time.Time
	MD5     string
}

type filesResp struct {
	FileListAO struct {
		Count      int      `json:"count"`
		FileList   []File   `json:"fileList"`
		FolderList []Folder `json:"folderList"`
	} `json:"fileListAO"`
}

type RespErr struct {
	ResCode    any      `json:"res_code"`
	ResMessage string   `json:"res_message"`
	Error_     string   `json:"error"`
	XMLName    xml.Name `xml:"error"`
	Code       string   `json:"code" xml:"code"`
	Message    string   `json:"message" xml:"message"`
	Msg        string   `json:"msg"`
	ErrorCode  string   `json:"errorCode"`
	ErrorMsg   string   `json:"errorMsg"`
}

func (e *RespErr) HasError() bool {
	switch v := e.ResCode.(type) {
	case float64:
		return v != 0
	case string:
		return v != ""
	}
	return (e.Code != "" && e.Code != "SUCCESS") || e.ErrorCode != "" || e.Error_ != ""
}

func (e *RespErr) Error() string {
	switch v := e.ResCode.(type) {
	case float64:
		if v != 0 {
			return fmt.Sprintf("res_code: %v, res_msg: %s", v, e.ResMessage)
		}
	case string:
		if v != "" {
			return fmt.Sprintf("res_code: %s, res_msg: %s", v, e.ResMessage)
		}
	}
	if e.Code != "" && e.Code != "SUCCESS" {
		if e.Msg != "" {
			return fmt.Sprintf("code: %s, msg: %s", e.Code, e.Msg)
		}
		if e.Message != "" {
			return fmt.Sprintf("code: %s, msg: %s", e.Code, e.Message)
		}
		return "code: " + e.Code
	}
	if e.ErrorCode != "" {
		return fmt.Sprintf("err_code: %s, err_msg: %s", e.ErrorCode, e.ErrorMsg)
	}
	if e.Error_ != "" {
		return fmt.Sprintf("error: %s, message: %s", e.Error_, e.Message)
	}
	return ""
}

type baseLoginParam struct {
	Lt           string
	ReqID        string
	ParamID      string
	CaptchaToken string
}

type QRLoginParam struct {
	UUID       string `json:"uuid"`
	EncodeUUID string `json:"encodeuuid"`
	EncryUUID  string `json:"encryuuid"`
}

// decodeAny unmarshals an 189 response that may be JSON or XML.
// getSessionForPC.action and friends answer with application/xml.
func decodeAny(data []byte, out any) error {
	trimmed := bytesTrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '<' {
		return xml.Unmarshal(trimmed, out)
	}
	return json.Unmarshal(trimmed, out)
}

func bytesTrimSpace(b []byte) []byte {
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\n' || b[0] == '\r' || b[0] == '\t') {
		b = b[1:]
	}
	for len(b) > 0 {
		c := b[len(b)-1]
		if c == ' ' || c == '\n' || c == '\r' || c == '\t' {
			b = b[:len(b)-1]
			continue
		}
		break
	}
	return b
}

type loginResp struct {
	Msg    string `json:"msg"`
	Result int    `json:"result"`
	ToURL  string `json:"toUrl"`
}

type encryptConfResp struct {
	Result int `json:"result"`
	Data   struct {
		Pre    string `json:"pre"`
		PubKey string `json:"pubKey"`
	} `json:"data"`
}

type userSessionResp struct {
	ResCode    int    `json:"res_code" xml:"res_code"`
	ResMessage string `json:"res_message" xml:"res_message"`
	LoginName  string `json:"loginName" xml:"loginName"`

	SessionKey    string `json:"sessionKey" xml:"sessionKey"`
	SessionSecret string `json:"sessionSecret" xml:"sessionSecret"`
}

type appSessionResp struct {
	userSessionResp
	AccessToken  string `json:"accessToken" xml:"accessToken"`
	RefreshToken string `json:"refreshToken" xml:"refreshToken"`
}

type initUploadResp struct {
	Data struct {
		UploadType     int    `json:"uploadType"`
		UploadHost     string `json:"uploadHost"`
		UploadFileID   string `json:"uploadFileId"`
		FileDataExists int    `json:"fileDataExists"`
	} `json:"data"`
}

type uploadURLsResp struct {
	Code string `json:"code"`
	Data map[string]struct {
		RequestURL    string `json:"requestURL"`
		RequestHeader string `json:"requestHeader"`
	} `json:"uploadUrls"`
}

type commitUploadResp struct {
	File struct {
		UserFileID String `json:"userFileId"`
		FileName   string `json:"fileName"`
		FileSize   int64  `json:"fileSize"`
		FileMD5    string `json:"fileMd5"`
		CreateDate Time   `json:"createDate"`
	} `json:"file"`
}

type batchTaskResp struct {
	TaskID string `json:"taskId"`
}

type batchTaskState struct {
	FailedCount    int    `json:"failedCount"`
	SkipCount      int    `json:"skipCount"`
	SubTaskCount   int    `json:"subTaskCount"`
	SuccessedCount int    `json:"successedCount"`
	TaskID         string `json:"taskId"`
	TaskStatus     int    `json:"taskStatus"` // 1 init, 2 conflict, 3 running, 4 done
}

type Capacity struct {
	Account string `json:"account"`
	Cloud   struct {
		FreeSize  int64 `json:"freeSize"`
		TotalSize int64 `json:"totalSize"`
		UsedSize  int64 `json:"usedSize"`
	} `json:"cloudCapacityInfo"`
}

// Params is an insertion-ordered (by key) query parameter set.
type Params map[string]string
