package backup

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// bucket is a small client for S3 with the few calls a backup needs.
type bucket struct {
	Remote
	secret string // not sealed any more
	http   *http.Client
	part   int64
}

func newBucket(r Remote, secret string) *bucket {
	return &bucket{Remote: r, secret: secret, part: 64 << 20, http: &http.Client{Timeout: 30 * time.Minute,
		// A redirect would send the request to an address that nobody has entered.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (b *bucket) key(name string) string {
	if b.Folder != "" {
		return b.Folder + "/" + name
	}
	return name
}

type s3Error struct {
	Code    string
	Message string
}

// do sends a signed request. The path style works with every provider.
func (b *bucket) do(ctx context.Context, method, name string, q url.Values, body []byte) (http.Header, []byte, error) {
	u := b.Endpoint + "/" + b.Bucket + "/" + b.key(name) // only characters that need no escaping, see Validate
	query := strings.ReplaceAll(q.Encode(), "+", "%20")
	if query != "" {
		u += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256(body)
	b.sign(req, query, hex.EncodeToString(sum[:]), time.Now().UTC())
	r, err := b.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer r.Body.Close()
	out, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if r.StatusCode/100 != 2 {
		var e s3Error
		if xml.Unmarshal(out, &e) == nil && e.Code != "" {
			return nil, nil, fmt.Errorf("the storage answered %s: %s", e.Code, e.Message[:min(len(e.Message), 200)])
		}
		return nil, nil, fmt.Errorf("the storage answered %s", r.Status)
	}
	return r.Header, out, err
}

// sign adds an AWS signature, version 4.
func (b *bucket) sign(req *http.Request, query, bodySum string, now time.Time) {
	at, date := now.Format("20060102T150405Z"), now.Format("20060102")
	req.Header.Set("X-Amz-Date", at)
	req.Header.Set("X-Amz-Content-Sha256", bodySum)
	const signed = "host;x-amz-content-sha256;x-amz-date"
	canon := strings.Join([]string{req.Method, req.URL.EscapedPath(), query,
		"host:" + req.URL.Host + "\nx-amz-content-sha256:" + bodySum + "\nx-amz-date:" + at + "\n", signed, bodySum}, "\n")
	scope := date + "/" + b.Region + "/s3/aws4_request"
	h := sha256.Sum256([]byte(canon))
	mac := func(key []byte, s string) []byte {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(s))
		return m.Sum(nil)
	}
	k := mac(mac(mac(mac([]byte("AWS4"+b.secret), date), b.Region), "s3"), "aws4_request")
	sig := mac(k, "AWS4-HMAC-SHA256\n"+at+"\n"+scope+"\n"+hex.EncodeToString(h[:]))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+b.AccessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+hex.EncodeToString(sig))
}

func (b *bucket) delete(ctx context.Context, name string) error {
	_, _, err := b.do(ctx, "DELETE", name, nil, nil)
	return err
}

// upload sends a file in parts, because one request is limited to 5 GB.
func (b *bucket) upload(ctx context.Context, name, file string) (err error) {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() <= b.part {
		body, err := io.ReadAll(f)
		if err == nil {
			err = b.retry(ctx, func() error { _, _, err := b.do(ctx, "PUT", name, nil, body); return err })
		}
		return err
	}
	size := max(b.part, st.Size()/9000+1) // at most 10,000 parts
	_, out, err := b.do(ctx, "POST", name, url.Values{"uploads": {""}}, nil)
	if err != nil {
		return err
	}
	var begun struct {
		UploadID string `xml:"UploadId"`
	}
	if err := xml.Unmarshal(out, &begun); err != nil || begun.UploadID == "" {
		return errors.New("the storage did not begin the upload")
	}
	defer func() {
		if err != nil { // or the parts would cost money for ever
			c, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			b.do(c, "DELETE", name, url.Values{"uploadId": {begun.UploadID}}, nil)
		}
	}()
	type part struct {
		PartNumber int
		ETag       string
	}
	var parts []part
	buf := make([]byte, size)
	for {
		n, rerr := io.ReadFull(f, buf)
		if n == 0 {
			break
		}
		no := len(parts) + 1
		var h http.Header
		if err := b.retry(ctx, func() (err error) {
			h, _, err = b.do(ctx, "PUT", name, url.Values{"partNumber": {strconv.Itoa(no)}, "uploadId": {begun.UploadID}}, buf[:n])
			return err
		}); err != nil {
			return err
		}
		parts = append(parts, part{no, h.Get("ETag")})
		if rerr != nil {
			break
		}
	}
	body, err := xml.Marshal(struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Part    []part
	}{Part: parts})
	if err != nil {
		return err
	}
	_, out, err = b.do(ctx, "POST", name, url.Values{"uploadId": {begun.UploadID}}, body)
	if err == nil && bytes.Contains(out, []byte("<Error>")) { // this call can fail with status 200
		err = errors.New("the storage could not put the parts together")
	}
	return err
}

func (b *bucket) retry(ctx context.Context, f func() error) (err error) {
	for _, wait := range []time.Duration{2 * time.Second, 10 * time.Second, 0} {
		if err = f(); err == nil || wait == 0 {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
	return err
}
