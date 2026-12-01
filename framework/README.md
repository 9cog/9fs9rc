# 9cog: Cognitive 9P Framework

A unified framework that integrates Plan 9 distributed computing, AI services,
and cognitive architecture into a single cohesive system.

## Vision

**Everything is a file. Everything is intelligent.**

9cog extends Plan 9's "everything is a file" philosophy to AI and cognitive
computing. AI services, knowledge graphs, and organizational models are all
exposed as 9P file servers, composable through the rc shell and accessible
from any 9P client.

## Architecture

```
┌──────────────────────────────────────────────────────────────┐
│                     User Interface Layer                      │
│  airc (rc shell) ─── REPL ─── CLI ─── Web Playground        │
├──────────────────────────────────────────────────────────────┤
│                     AI Services Layer                         │
│  aichat engine: 20+ LLM providers, RAG, agents, functions   │
├──────────────────────────────────────────────────────────────┤
│                     Cognitive Layer                           │
│  cogpwsh: Knowledge graph, pattern matching, truth values    │
│  120c: Organizational topology, Phoenix Engine lifecycle     │
├──────────────────────────────────────────────────────────────┤
│                     Filesystem Layer                          │
│  /ai/sessions/  /ai/models/  /ai/features/  /ai/knowledge/  │
│  Synthetic 9P files exposing all services as file operations │
├──────────────────────────────────────────────────────────────┤
│                     9P Protocol Layer                         │
│  go9p (Go) ── diod (C) ── lua9p (Lua) ── plan9/lib9p (C)   │
│  TCP, RDMA, Unix socket, FD transports                       │
└──────────────────────────────────────────────────────────────┘
```

## Repository Map

| Repository | Role | Language | Layer |
|------------|------|----------|-------|
| [9fs9rc](https://github.com/9cog/9fs9rc) | **Integration hub** — framework core, `aifs` AI filesystem server | Go/C | Filesystem |
| [go9p](https://github.com/9-p9/go9p) | 9P client/server library that `aifs` is built on | Go | Protocol |
| [diod](https://github.com/9-p9/diod) | Production 9P2000.L server with multi-transport | C | Protocol |
| [lua9p](https://github.com/9-p9/lua9p) | Lightweight 9P client for scripting | Lua | Protocol |
| [plan9](https://github.com/9-p9/plan9) | Plan 9 4th Ed — reference implementation, lib9p | C | Protocol |
| [aichat](https://github.com/9cog/aichat) | Multi-LLM engine with RAG, agents, function calling | Rust | AI Services |
| [cogpwsh](https://github.com/9cog/cogpwsh) | OpenCog knowledge graph + GitHub API | PowerShell | Cognitive |
| [120c](https://github.com/9cog/120c) | Organizational topology modeling + visualization | Python | Cognitive |
| [airc](https://github.com/9cog/airc) | rc shell with AI tool integration | C | Interface |

## Quick Start

### 1. Start the LLM backend and the AI filesystem server

`aifs` does not talk to model providers itself. It forwards each exchange to an
OpenAI-compatible endpoint, normally [aichat](https://github.com/9cog/aichat):

```bash
aichat --serve                       # backend on http://127.0.0.1:8000/v1
go run ./cmd/aifs                    # 9P on 127.0.0.1:5641
```

`aifs` flags: `-listen`, `-backend`, `-model`, `-state file.json`,
`-config file.json`. Without `-state`, everything is lost when the server
exits; with it, sessions, the knowledge graph, the active model and the
lifecycle phase are saved after every change and restored at startup. If the
backend needs a key, put it in the environment variable named by
`backend.api_key_env` (default `AIFS_API_KEY`); keys are never read from the
config file. At startup the model list is taken from the backend's `/v1/models`.

### 2. Mount and talk to it

```bash
# Linux
mount -t 9p -o trans=tcp,port=5641,version=9p2000,uname=$USER 127.0.0.1 /ai
```

```rc
id=`{cat /ai/sessions/clone}          # each open of clone makes a new session
echo 'explain quicksort' > /ai/sessions/$id/stream   # returns at once
cat /ai/sessions/$id/stream           # prints the answer as it is produced
cat /ai/sessions/$id/history          # the whole conversation
```

For scripts, `ctl` is the blocking form: the write returns when the answer is
complete (or fails), and reading `ctl` gives the latest answer.

With [airc](https://github.com/9cog/airc), source `9cog.rc` and use `ai 'explain quicksort'`.

### 3. Query the knowledge graph

```rc
echo 'node ConceptNode Cat' > /ai/knowledge/ctl
echo 'node ConceptNode Animal 1.0 0.9' > /ai/knowledge/ctl
cat /ai/knowledge/concepts            # id, name, truth value
echo 'link InheritanceLink 1 2 tv 0.95 0.8' > /ai/knowledge/ctl
echo 'InheritanceLink 2 1' > /ai/knowledge/query
cat /ai/knowledge/query               # your last result (kept per user)
```

Asserting a node or link that already exists revises its truth value instead
of adding a duplicate. The query form is `LinkType atom_id [slot]`.

The graph also reasons and pays attention:

```rc
echo infer > /ai/knowledge/ctl        # Cat->Mammal, Mammal->Animal gives Cat->Animal
cat /ai/knowledge/relations           # inferred links are marked
cat /ai/knowledge/attention           # what the graph is focused on
```

- **Inference** is forward-chaining deduction over `InheritanceLink` only.
  Strength is the product of the premises' strengths (a lower bound of PLN's
  full deduction formula, which needs term probabilities this graph does not
  hold); confidence is the product of their confidences, discounted. Inferred
  links never overwrite or reinforce stated ones.
- **Attention** is a short-term importance per atom that rises when an atom is
  used, spreads to its neighbours and decays (`stimulate id`, `tick`). It is a
  small relative of OpenCog's ECAN, without the economics.
- **Chat uses both.** When a session question mentions a concept by name, that
  concept is stimulated and the links about it are sent to the model with the
  question, most important first.

### 4. One-shot prompts, embeddings and documents

```rc
echo 'name three sorting algorithms' > /ai/complete; cat /ai/complete
echo 'some text' > /ai/embed; cat /ai/embed        # the vector, space separated

{echo notes; cat notes.txt} > /ai/rag/add          # first line is the name
cat /ai/rag/add                                    # "added notes: 12 chunks", or the error
echo 'what did we decide about caching?' > /ai/rag/query; cat /ai/rag/query
```

`rag/query` embeds the question, takes the four most similar chunks and has
the model answer from them, listing its sources. `rag/search` returns the
chunks without asking the model; `rag/docs` lists what is indexed;
`echo remove notes > /ai/rag/ctl` drops a document. Retrieval is by embedding
similarity only (no keyword ranking, no reranker), and needs an embedding model
in the backend (`-embed-model`, or the first one aichat lists).

### 5. Map an organization onto the topology

The topology is the 120-cell: 600 vertices (people, services, ideas), 1200
edges (ties between them) and 120 cells (working groups).

```rc
echo 'name vertex 0 alice' > /ai/topology/ctl
echo 'name cell 3 platform team' > /ai/topology/ctl
echo 'weight 0 1 2.5' > /ai/topology/ctl      # only between joined vertices
cat /ai/topology/vertices                      # id, name, influence, 3D position
cat /ai/topology/json > topology.json          # everything, for other tools
```

[120c](https://github.com/9cog/120c) reads that JSON, analyses and draws it,
and can send names, weights and the phase back by writing a document to
`/ai/topology/import` (read the same file for the result). An import is applied
whole or not at all, and only if it describes the same geometry.
`aifs -dump-topology` prints the document without starting the server.

## Core Concepts

### AI-as-Filesystem

```
/ai/
├── features/           # one descriptor per capability, with its path
├── sessions/
│   ├── clone           # open + read: allocates a session, returns its ID
│   └── {id}/           # mode 0700, owned by the user who cloned it
│       ├── ctl         # write a query (blocks); read the latest answer
│       ├── stream      # write a query (returns at once); read follows the answer
│       ├── history     # full conversation log
│       ├── context     # key=value lines sent to the model as context
│       ├── model       # this session's model (read/write)
│       └── meta        # id, user, model, created, message count
├── models/
│   ├── list            # models the backend serves
│   └── active          # model given to new sessions (read/write)
├── knowledge/          # stats, concepts, relations, attention, query, ctl
├── complete            # one-shot prompt, no session (result kept per user)
├── embed               # text in, embedding vector out
├── rag/                # add, docs, search, query, ctl
├── topology/           # vertices, edges, cells, lifecycle, json, import, ctl
└── config              # read-only server settings
```

### Security

The server speaks plain 9P2000 with no authentication: a client is whoever its
attach name says it is. Session ownership therefore prevents accidents between
users, not a deliberate impostor. `aifs` listens on loopback by default; to
serve other machines, put an authenticating transport in front of it.

### Status

Working and tested end to end over 9P: sessions, model selection, streaming
replies, the knowledge graph with deduction and attention, `complete`, `embed`,
`rag`, the 120-cell topology, and persistence. It has been run against a real
`aichat --serve`, with a stand-in provider behind it.

Not done: authentication; a Linux kernel mount has not been tried; the
knowledge graph is not fed from cogpwsh; the
Hurd/Cognumach bridge described in cogpwsh's AGI-OS notes does not exist.

### Sibling repositories

`repos.json` records the commit of each sibling repository this framework was
last checked against, and `scripts/fetch-repos.sh [dir]` clones them at those
commits.

## Design Principles

1. **Everything is a file** — All services accessible via 9P file operations
2. **Composability** — Shell pipes connect AI, knowledge, and visualization
3. **Per-user sessions** — Each shell clones its own session, private to its user
4. **Protocol-first** — 9P2000 as the universal integration protocol
5. **Language-agnostic** — Go, C, Lua, Rust, Python, PowerShell all participate
6. **Distributed by default** — Services can run on different machines
7. **Cognitive awareness** — Knowledge graph tracks system state and relationships

## License

Individual components retain their original licenses. Framework integration
code is MIT licensed.
