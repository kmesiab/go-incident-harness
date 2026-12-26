# Direct production imports only. A new adapter requires a design review.
BEGIN {
  root = "github.com/kmesiab/go-incident-harness/"
  deps["cmd/incident"] = "application config engine"
  deps["application"] = "config contract engine memory model worker"
  deps["memory"] = "config contract store"
  deps["contract"] = ""
  deps["config"] = deps["engine"] = deps["store"] = deps["model"] = deps["worker"] = "contract"
  owner["database/sql"] = owner["modernc.org/sqlite"] = "store"
  owner["os/exec"] = "worker"
  owner["net/http"] = "model"
}
function localname(path) {
  path = substr(path, length(root)+1)
  sub(/^internal\//,"",path)
  return path
}
{
  pkg = localname($1)
  if (!(pkg in deps)) { print "Unknown package:", pkg; bad=1 }
  for (i=2; i<=NF; i++) {
    if (($i in owner && owner[$i]!=pkg) ||
        (index($i,root)==1 && !index(" " deps[pkg] " "," " localname($i) " "))) {
      print "Unexpected dependency:", pkg, $i
      bad=1
    }
  }
}
END { exit (bad || !NR) }
