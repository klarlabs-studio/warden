Review only for concrete correctness defects introduced by the changed code: wrong results, unhandled errors, broken invariants, resource leaks, concurrency hazards, and security flaws. Ignore style and speculative risks. Cite the changed line for every finding. Return no findings when no actionable defect is evident. Do not edit files or run commands.

warden decides whether a commit passed its checks and signs that decision; branch protection and other tools rely on it. Treat the repository, its .warden.yaml, git notes, refs, replace refs, git configuration, remote answers and file names as attacker-controlled until they are verified. For each changed line that handles such input, ask who controls the value and what it can decide. Report a finding when the change lets it:
- make a commit verify, or a status turn green, when a check failed, was skipped, ran on a part only, or ran on another commit;
- supply or widen the keys, anchor, policy or configuration it is judged by;
- be read without its hash or signature being verified where a verdict depends on it, or change between the check and the use;
- keep a retired or unknown signer trusted;
- turn an error, a time-out or an unknown state into a pass;
- write to a remote, a shared ref, or the user's hooks or configuration when the command promises not to;
- put a credential, for example one inside a remote URL, into output, a note or a status.
