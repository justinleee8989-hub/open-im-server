// Copyright © 2023 OpenIM. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package third

import (
	"context"
	"testing"
	"time"

	"github.com/openimsdk/open-im-server/v3/pkg/common/storage/controller"
	"github.com/openimsdk/open-im-server/v3/pkg/common/storage/model"
	"github.com/openimsdk/protocol/third"
	"github.com/openimsdk/tools/errs"
	"github.com/openimsdk/tools/mcontext"
	"github.com/openimsdk/tools/s3"
	"github.com/openimsdk/tools/s3/cont"
)

// sizeS3 is object storage that records what reached it.
type sizeS3 struct {
	controller.S3Database
	initiated, formData, stored int
	completedSize               int64
}

func (s *sizeS3) InitiateMultipartUpload(context.Context, string, int64, time.Duration, int, string) (*cont.InitiateUploadResult, error) {
	s.initiated++
	return &cont.InitiateUploadResult{UploadID: "u"}, nil
}

func (s *sizeS3) CompleteMultipartUpload(context.Context, string, []string) (*cont.UploadResult, error) {
	return &cont.UploadResult{Size: s.completedSize, Key: "k"}, nil
}

func (s *sizeS3) FormData(context.Context, string, int64, string, time.Duration) (*s3.FormData, error) {
	s.formData++
	return &s3.FormData{}, nil
}

func (s *sizeS3) SetObject(context.Context, *model.Object) error {
	s.stored++
	return nil
}

func sizeServer(limit int64) (*thirdServer, *sizeS3) {
	db := &sizeS3{}
	conf := &Config{}
	conf.RpcConfig.Object.MaxUploadSize = limit
	return &thirdServer{s3dataBase: db, config: conf}, db
}

func uploader() context.Context {
	return mcontext.SetOpUserID(context.Background(), "alice")
}

func TestInitiateMultipartUploadRefusesOversizedFiles(t *testing.T) {
	srv, db := sizeServer(1000)
	_, err := srv.InitiateMultipartUpload(uploader(), &third.InitiateMultipartUploadReq{Hash: "h", Name: "alice/f", Size: 1001, MaxParts: 1})
	if !errs.ErrArgs.Is(err) || db.initiated != 0 {
		t.Fatalf("oversized upload: err=%v initiated=%d", err, db.initiated)
	}
	if _, err := srv.InitiateMultipartUpload(uploader(), &third.InitiateMultipartUploadReq{Hash: "h", Name: "alice/f", Size: 1000, MaxParts: 1}); err != nil || db.initiated != 1 {
		t.Fatalf("upload at the limit: err=%v initiated=%d", err, db.initiated)
	}
}

func TestCompleteMultipartUploadChecksStoredSize(t *testing.T) {
	srv, db := sizeServer(1000)
	db.completedSize = 5000 // more than was declared at the start
	_, err := srv.CompleteMultipartUpload(uploader(), &third.CompleteMultipartUploadReq{UploadID: "u", Name: "alice/f", Parts: []string{"p"}})
	if !errs.ErrArgs.Is(err) || db.stored != 0 {
		t.Fatalf("oversized completed object: err=%v stored=%d", err, db.stored)
	}
}

func TestInitiateFormDataRefusesOversizedFiles(t *testing.T) {
	srv, db := sizeServer(1000)
	_, err := srv.InitiateFormData(uploader(), &third.InitiateFormDataReq{Name: "alice/f", Size: 1001})
	if !errs.ErrArgs.Is(err) || db.formData != 0 {
		t.Fatalf("oversized form upload: err=%v formData=%d", err, db.formData)
	}
}

func TestMaxUploadSizeDefault(t *testing.T) {
	srv, _ := sizeServer(0)
	if srv.maxUploadSize() != defaultMaxUploadSize || defaultMaxUploadSize < 256<<20 {
		t.Fatalf("default max upload %d", srv.maxUploadSize())
	}
	if err := srv.checkUploadSize(100 << 20); err != nil {
		t.Fatalf("a 100 MiB attachment was refused: %v", err)
	}
}
