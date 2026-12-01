package aifs

import (
	"errors"
	"fmt"
	"time"

	"github.com/rminnich/go9p"
)

// NineP serves an FSNode tree over 9P2000 using go9p.
//
// Users are identified by the name they attach with; there is no
// authentication, so session ownership protects against accidents, not
// against a client that lies about its name. Listen on a trusted interface
// or put an authenticating transport (e.g. diod with MUNGE) in front.
type NineP struct {
	go9p.Srv
	root  *FSNode
	start uint32
}

// NewNineP creates a 9P server for the given AI filesystem server.
func NewNineP(srv *Server) *NineP {
	n := &NineP{root: FSTree(srv), start: uint32(time.Now().Unix())}
	n.Id = "aifs"
	n.Dotu = false // plain 9P2000: users are names, not numeric IDs
	n.Upool = namedUsers{}
	return n
}

// ListenAndServe starts the server and blocks serving connections.
func (n *NineP) ListenAndServe(network, addr string) error {
	if !n.Start(n) {
		return errors.New("aifs: 9P server failed to start")
	}
	return n.StartNetListener(network, addr)
}

// namedUsers accepts any user name, as Plan 9 file servers without an auth
// server do.
type namedUsers struct{}

type namedUser string

func (u namedUser) Name() string               { return string(u) }
func (u namedUser) Id() int                    { return -1 }
func (u namedUser) Groups() []go9p.Group       { return nil }
func (u namedUser) IsMember(g go9p.Group) bool { return false }
func (u namedUser) Members() []go9p.User       { return nil }

func (namedUsers) Uid2User(uid int) go9p.User          { return namedUser(fmt.Sprintf("uid%d", uid)) }
func (namedUsers) Uname2User(uname string) go9p.User   { return namedUser(uname) }
func (namedUsers) Gid2Group(gid int) go9p.Group        { return namedUser(fmt.Sprintf("gid%d", gid)) }
func (namedUsers) Gname2Group(gname string) go9p.Group { return namedUser(gname) }

// fidState is the per-fid state: the path walked from the root, and once
// the fid is open, the node serving I/O and a snapshot of what it returned.
type fidState struct {
	path    []*FSNode // root first; the last element is the fid's node
	handle  *FSNode
	data    []byte   // file content, captured at the first read at offset 0
	dirents [][]byte // packed directory entries
}

func (f *fidState) node() *FSNode { return f.path[len(f.path)-1] }

func (n *NineP) qid(node *FSNode) go9p.Qid {
	q := go9p.Qid{Path: node.Path}
	if node.IsDir() {
		q.Type = go9p.QTDIR
	}
	return q
}

func (n *NineP) stat(node *FSNode) *go9p.Dir {
	owner := node.Owner
	if owner == "" {
		owner = "aifs"
	}
	mode := node.Mode & 0777
	if node.IsDir() {
		mode |= go9p.DMDIR
	}
	return &go9p.Dir{
		Qid: n.qid(node), Mode: mode, Name: node.Name,
		Atime: n.start, Mtime: n.start,
		Uid: owner, Gid: owner, Muid: owner,
	}
}

func userName(fid *go9p.SrvFid) string {
	if fid.User == nil {
		return ""
	}
	return fid.User.Name()
}

func (n *NineP) Attach(req *go9p.SrvReq) {
	// go9p resolves the user by numeric ID whenever the decoded n_uname is
	// not NOUID, which on a plain 9P2000 attach (no n_uname on the wire)
	// yields uid 0 for everyone. Use the name the client attached with.
	if !req.Conn.Dotu {
		req.Fid.User = namedUser(req.Tc.Uname)
	}
	req.Fid.Aux = &fidState{path: []*FSNode{n.root}}
	q := n.qid(n.root)
	req.RespondRattach(&q)
}

func (n *NineP) Walk(req *go9p.SrvReq) {
	fid := req.Fid.Aux.(*fidState)
	user := userName(req.Fid)
	names := req.Tc.Wname
	path := append([]*FSNode(nil), fid.path...)
	qids := make([]go9p.Qid, 0, len(names))
	var failure error = go9p.Enoent
	for _, name := range names {
		cur := path[len(path)-1]
		if name == ".." {
			if len(path) > 1 {
				path = path[:len(path)-1]
			}
		} else {
			if !cur.IsDir() {
				failure = go9p.Enotdir
				break
			}
			if !cur.CanAccess(user) {
				failure = go9p.Eperm
				break
			}
			next := cur.Walk(name)
			if next == nil {
				break
			}
			path = append(path, next)
		}
		qids = append(qids, n.qid(path[len(path)-1]))
	}
	if len(names) > 0 && len(qids) == 0 {
		req.RespondError(failure)
		return
	}
	if len(qids) == len(names) {
		req.Newfid.Aux = &fidState{path: path}
	}
	req.RespondRwalk(qids)
}

func (n *NineP) Open(req *go9p.SrvReq) {
	fid := req.Fid.Aux.(*fidState)
	node := fid.node()
	wantWrite := req.Tc.Mode&3 == go9p.OWRITE || req.Tc.Mode&3 == go9p.ORDWR
	if wantWrite && node.Mode&0222 == 0 {
		req.RespondError(go9p.Eperm)
		return
	}
	handle, err := node.Open(userName(req.Fid))
	if err != nil {
		req.RespondError(toError(err))
		return
	}
	fid.handle = handle
	q := n.qid(node)
	req.RespondRopen(&q, 0)
}

func (n *NineP) Read(req *go9p.SrvReq) {
	fid := req.Fid.Aux.(*fidState)
	if fid.handle == nil {
		req.RespondError(go9p.Ebaduse)
		return
	}
	tc := req.Tc
	if fid.handle.IsDir() {
		n.readDir(req, fid)
		return
	}
	if fid.handle.ReadAtFn != nil {
		data, err := fid.handle.ReadAtFn(tc.Offset, tc.Count)
		if err != nil {
			req.RespondError(toError(err))
			return
		}
		req.RespondRread(data)
		return
	}
	if tc.Offset == 0 || fid.data == nil {
		// Snapshot once per pass so a multi-message read sees one
		// consistent version of a synthetic file.
		fid.data = []byte{}
		if fid.handle.ReadFn != nil {
			fid.data = []byte(fid.handle.ReadFn())
		}
	}
	if tc.Offset >= uint64(len(fid.data)) {
		req.RespondRread(nil)
		return
	}
	data := fid.data[tc.Offset:]
	if uint64(len(data)) > uint64(tc.Count) {
		data = data[:tc.Count]
	}
	req.RespondRread(data)
}

// readDir returns whole directory entries only, as 9P requires.
func (n *NineP) readDir(req *go9p.SrvReq, fid *fidState) {
	tc := req.Tc
	if tc.Offset == 0 {
		fid.dirents = nil
		for _, child := range fid.handle.List() {
			fid.dirents = append(fid.dirents, go9p.PackDir(n.stat(child), req.Conn.Dotu))
		}
	}
	var off uint64
	var out []byte
	for _, ent := range fid.dirents {
		if off >= tc.Offset {
			if len(out)+len(ent) > int(tc.Count) {
				break
			}
			out = append(out, ent...)
		}
		off += uint64(len(ent))
	}
	req.RespondRread(out)
}

func (n *NineP) Write(req *go9p.SrvReq) {
	fid := req.Fid.Aux.(*fidState)
	if fid.handle == nil || fid.handle.WriteFn == nil {
		req.RespondError(go9p.Eperm)
		return
	}
	// Each write is one message to the file, as with Plan 9 ctl files; the
	// offset is ignored.
	if err := fid.handle.WriteFn(string(req.Tc.Data)); err != nil {
		req.RespondError(toError(err))
		return
	}
	req.RespondRwrite(uint32(len(req.Tc.Data)))
}

func (n *NineP) Clunk(req *go9p.SrvReq) {
	if fid, ok := req.Fid.Aux.(*fidState); ok && fid.handle != nil && fid.handle.CloseFn != nil {
		handle := fid.handle
		fid.handle = nil
		if err := handle.CloseFn(); err != nil {
			req.RespondError(toError(err))
			return
		}
	}
	req.RespondRclunk()
}

func (n *NineP) Stat(req *go9p.SrvReq) {
	req.RespondRstat(n.stat(req.Fid.Aux.(*fidState).node()))
}

func (n *NineP) Create(req *go9p.SrvReq) { req.RespondError(go9p.Eperm) }
func (n *NineP) Remove(req *go9p.SrvReq) { req.RespondError(go9p.Eperm) }
func (n *NineP) Wstat(req *go9p.SrvReq)  { req.RespondError(go9p.Eperm) }

func toError(err error) error {
	if errors.Is(err, ErrPermission) {
		return go9p.Eperm
	}
	return &go9p.Error{Err: err.Error(), Errornum: go9p.EIO}
}
