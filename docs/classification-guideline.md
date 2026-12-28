# GitHub Star Classification Guideline

This rubric defines **12 thematic lists + 1 deterministic lifecycle list (`Archived / Stale`)** (= 13 total, well within GitHub's 32-list ceiling). It was derived from an unbiased review of all **131** starred repositories on `andreassag` without consulting existing GitHub Lists.

## Thematic Lists (`ALLOWED_LISTS_JSON`)

| # | GitHub List Name | Inclusion Criteria | Representative Repositories |
| --- | --- | --- | --- |
| 1 | `Comparative & microbial genomics` | Prokaryotic genome assembly, scaffolding, dereplication, annotation, alignment, sequence search/clustering, pangenomics, phylogenomics, GWAS | `bakta`, `MMseqs2`, `diamond`, `PPanGGOLiN`, `pangraph`, `drep`, `RagTag`, `SCARAP`, `Scoary`, `trimal`, `snp-sites`, `nf-core/bacass`, `gps-pipeline` |
| 2 | `MGEs, AMR & Natural Products` | Mobile genetic elements (plasmids, phages, ICEs, viral detection, anti-phage defense), AMR/virulence screening, biosynthetic gene clusters (BGCs) & secondary metabolites | `genomad`, `mob-suite`, `defense-finder`, `VirSorter2`, `abricate`, `rgi`, `antismash`, `BiG-SCAPE`, `bigslice`, `clinker`, `cblaster`, `nf-core/funcscan` |
| 3 | `Metagenomics & Omics Pipelines` | Metagenomic community/metabolic modeling, contig/taxonomic binning, RNA-seq/transcriptomics, workflow engines, and bioinformatics QC reporting | `metaGEM`, `CAMISIM`, `whokaryote`, `tiara`, `nf-core/rnaseq`, `DEGify`, `MultiQC`, `nextflow`, `prefect`, `Awesome-Bioinformatics` |
| 4 | `Bio-Libraries & Formats` | General bioinformatics SDKs, sequence/alignment file format libraries, genomic compressors, primer design, and feature plotting libraries | `htslib`, `sracha-rs`, `mbgc`, `genozip`, `biopython`, `scikit-bio`, `biotite`, `biocode`, `DnaFeaturesViewer`, `primer3` |
| 5 | `Structural, Chem & Lab` | Structural biology & MD analysis, peptide/small-molecule modeling, generative chemistry, wet-lab robotics/automation, and scientific illustration | `SIFTS`, `QuickPCA`, `pepfunn`, `SyntheMol`, `pylabrobot`, `biocartoon` |
| 6 | `Bioimaging, CV & Annotation` | Microscopy and bioimage pipelines, computer vision object detection/segmentation models, and image/dataset labeling interfaces | `BiaPy`, `CellProfiler`, `RT-DETR`, `make-sense`, `label-studio` |
| 7 | `AI Agents, MCP & LLM Tooling` | Agent harnesses, skills, multi-agent workflows, MCP servers, context/token compression, local LLM inference engines, and model architectures | `graphify`, `scientific-agent-skills`, `preloop`, `harnss`, `rtk`, `headroom`, `colibri`, `exo`, `awesome-mcp-servers`, `colab-mcp`, `inkscape_mcp`, `agy-memory-engine` |
| 8 | `ML & Data Science` | General ML/DL frameworks, high-performance tabular/dataframe engines, statistical scripting, and ML compilers | `pytorch`, `scikit-learn`, `polars`, `TargetNet`, `C-Asterisk-Alpha`, `RScripts` |
| 9 | `Research & Knowledge Management` | Academic literature managers, Zotero plugins, local document/note search, academic CV generators, and document archiving | `zotero-better-notes`, `zotero-mcp`, `rendercv`, `paperless-ngx`, `qmd` |
| 10 | `DevTools, Shells & Languages` | Package managers, linters, type checkers, editors, formatters, git/CI runners, app/web frameworks, and shell dotfiles | `uv`, `ruff`, `ty`, `vscode`, `prettier`, `git`, `act`, `wails`, `oh-my-bash`, `Dotfiles` |
| 11 | `Containers & Infra` | Container runtimes, lightweight VMs, cluster orchestration, and deployment infrastructure | `kubernetes`, `lima`, `apple/container`, `UTM` |
| 12 | `Desktop, Privacy & Misc` | Self-hosted network/ad blocking, browser extensions, multimedia processors, desktop/macOS utilities, and robotics | `pi-hole`, `uBlock`, `FFmpeg`, `CopyQ`, `awesome-mac`, `openpilot` |

## Lifecycle List (Deterministic Dual-Tag)

- **`Archived / Stale`**: Applied deterministically in Go code alongside the repository's thematic list(s) whenever `isArchived == true` **or** `pushedAt` is older than `STALE_AFTER_DAYS` (default `730` days). Repositories are **never** automatically unstarred.

## Multi-List Assignment Rules

- Each repository receives **1 to 3** thematic lists (never zero, never outside `ALLOWED_LISTS`).
- Cross-cutting tools belong in multiple lists, for example:
  - `K-Dense-AI/scientific-agent-skills` -> `AI Agents, MCP & LLM Tooling`, `Bio-Libraries & Formats`
  - `54yyyu/zotero-mcp` -> `AI Agents, MCP & LLM Tooling`, `Research & Knowledge Management`
  - `BiaPyX/BiaPy` -> `Bioimaging, CV & Annotation`, `ML & Data Science`
  - `nf-core/funcscan` -> `MGEs, AMR & Natural Products`, `Metagenomics & Omics Pipelines`
