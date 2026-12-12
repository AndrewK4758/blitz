// Copyright 2026 Retail Cortex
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

package bridge

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"strings"

	"connectrpc.com/connect"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// PromptBlockKind identifies the payload type of a PromptBlock.
type PromptBlockKind string

const (
	// BlockText is plain or Markdown user prompt text.
	BlockText PromptBlockKind = "text"
	// BlockImage is an inline base64-encoded image uploaded via AddImage.
	BlockImage PromptBlockKind = "image"
	// BlockResource is embedded resource text attached via ContextBlock.
	BlockResource PromptBlockKind = "resource"
	// BlockResourceLink is a linked resource reference attached via ContextBlock.
	BlockResourceLink PromptBlockKind = "resource_link"
)

// PromptBlock is a protocol-agnostic content block within a user prompt
// (Implements: ACP-04).
type PromptBlock struct {
	Kind        PromptBlockKind
	Text        string
	Data        string
	MIMEType    string
	URI         string
	Name        string
	Title       string
	Description string
}

// PromptInput is the protocol-agnostic input to Core.RunTurn
// (Implements: ACP-04).
type PromptInput struct {
	Blocks []PromptBlock
}

// buildTurn converts protocol-agnostic prompt blocks into a pb.Turn, uploading
// inline images via WorkspaceService.AddImage and attaching resource blocks via
// ContextBlock (Implements: ACP-04).
func (c *Core) buildTurn(ctx context.Context, dir string, input PromptInput) (*pb.Turn, error) {
	var (
		texts    []string
		imageIDs []string
		contexts []*pb.ContextBlock
	)

	imgIdx := 0
	for _, b := range input.Blocks {
		switch b.Kind {
		case BlockText:
			texts = appendResourceText(texts, b.Text)
		case BlockImage:
			imgIdx++
			id, err := c.uploadImageBlock(ctx, dir, b, imgIdx)
			if err != nil {
				return nil, err
			}
			if id != "" {
				imageIDs = append(imageIDs, id)
			}
		case BlockResource, BlockResourceLink:
			contexts = append(contexts, contextBlockForResource(b))
		}
	}

	return &pb.Turn{
		Text:     strings.Join(texts, "\n"),
		ImageIds: imageIDs,
		Context:  contexts,
	}, nil
}

func appendResourceText(texts []string, text string) []string {
	if text == "" {
		return texts
	}
	return append(texts, text)
}

func (c *Core) uploadImageBlock(ctx context.Context, dir string, b PromptBlock, index int) (string, error) {
	raw, err := decodeBase64(b.Data)
	if err != nil {
		return "", fmt.Errorf("%w: decode image base64: %v", ErrInvalidParams, err)
	}
	name := imageFilename(b.Name, b.MIMEType, index)
	resp, err := c.clients.Workspaces.AddImage(ctx, connect.NewRequest(&pb.AddImageRequest{
		Workspace: dir,
		Name:      name,
		Data:      raw,
	}))
	if err != nil {
		return "", fmt.Errorf("upload prompt image %s: %w", name, err)
	}
	return resp.Msg.GetImage().GetId(), nil
}

func contextBlockForResource(b PromptBlock) *pb.ContextBlock {
	title := firstNonEmpty(b.Title, b.Name, b.URI)
	if b.Kind == BlockResourceLink {
		return &pb.ContextBlock{
			Kind:  "resource_link",
			Url:   b.URI,
			Title: title,
			Text:  firstNonEmpty(b.Description, b.URI),
		}
	}
	return &pb.ContextBlock{
		Kind:  "resource",
		Url:   b.URI,
		Title: title,
		Text:  b.Text,
	}
}

func decodeBase64(data string) ([]byte, error) {
	data = strings.TrimSpace(data)
	if data == "" {
		return nil, errors.New("empty image payload")
	}
	if raw, err := base64.StdEncoding.DecodeString(data); err == nil {
		return raw, nil
	}
	return base64.RawStdEncoding.DecodeString(data)
}

func imageFilename(name, mimeType string, index int) string {
	if strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name)
	}
	ext := ".png"
	if mimeType != "" {
		if exts, err := mime.ExtensionsByType(mimeType); err == nil && len(exts) > 0 {
			ext = exts[0]
		}
	}
	return fmt.Sprintf("acp-image-%d%s", index, ext)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
