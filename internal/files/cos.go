package files

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"time"

	cos "github.com/tencentyun/cos-go-sdk-v5"
)

type COS struct{ client *cos.Client }

func NewCOS(bucket, region, secretID, secretKey, token string) (*COS, error) {
	if bucket == "" || region == "" || secretID == "" || secretKey == "" {
		return nil, errors.New("COS_BUCKET, COS_REGION, COS_SECRET_ID and COS_SECRET_KEY are required together")
	}
	u, err := cos.NewBucketURL(bucket, region, true)
	if err != nil {
		return nil, err
	}
	client := cos.NewClient(&cos.BaseURL{BucketURL: u}, &http.Client{Timeout: 45 * time.Second, Transport: &cos.AuthorizationTransport{SecretID: secretID, SecretKey: secretKey, SessionToken: token}})
	return &COS{client: client}, nil
}

func (s *COS) SignPut(ctx context.Context, key string, in Input) (string, error) {
	h := http.Header{}
	h.Set("Content-Type", in.ContentType)
	h.Set("Content-Length", strconv.FormatInt(in.SizeBytes, 10))
	h.Set("x-cos-forbid-overwrite", "true")
	u, err := s.client.Object.GetPresignedURL2(ctx, http.MethodPut, key, uploadLifetime, &cos.PresignedURLOptions{Header: &h})
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

func (s *COS) Inspect(ctx context.Context, key string) (int64, string, []byte, error) {
	head, err := s.client.Object.Head(ctx, key, nil)
	if cos.IsNotFoundError(err) {
		return 0, "", nil, ErrPending
	}
	if err != nil {
		return 0, "", nil, err
	}
	head.Body.Close()
	data, err := s.client.Object.Get(ctx, key, &cos.ObjectGetOptions{Range: "bytes=0-511"})
	if err != nil {
		return 0, "", nil, err
	}
	defer data.Body.Close()
	prefix, err := io.ReadAll(io.LimitReader(data.Body, 512))
	return head.ContentLength, head.Header.Get("Content-Type"), prefix, err
}

func (s *COS) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	r, err := s.client.Object.Get(ctx, key, nil)
	if err != nil {
		return nil, err
	}
	return r.Body, nil
}

func (s *COS) Download(ctx context.Context, key, name string) (string, error) {
	q := url.Values{"response-content-disposition": {mime.FormatMediaType("attachment", map[string]string{"filename": name})}}
	u, err := s.client.Object.GetPresignedURL2(ctx, http.MethodGet, key, 5*time.Minute, &cos.PresignedURLOptions{Query: &q})
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

func (s *COS) Delete(ctx context.Context, key string) error {
	r, err := s.client.Object.Delete(ctx, key)
	if cos.IsNotFoundError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.Body.Close()
}

func (s *COS) PutExample(ctx context.Context, key string, data []byte) error {
	r, err := s.client.Object.Put(ctx, key, bytes.NewReader(data), &cos.ObjectPutOptions{ObjectPutHeaderOptions: &cos.ObjectPutHeaderOptions{ContentType: "image/png"}})
	if err != nil {
		return err
	}
	return r.Body.Close()
}
