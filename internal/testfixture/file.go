package testfixture

import (
	"context"
	"time"
)

func ReadyFile(ctx context.Context, db Writer, owner int64, purpose, id string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO media_files(id,object_key,owner_id,purpose,name,content_type,size_bytes,state,created_at)
		VALUES(?,?,?,?,?,'image/png',32,'ready',?)`, id, "files/"+id, owner, purpose, id+".png", time.Now().Unix())
	return err
}
