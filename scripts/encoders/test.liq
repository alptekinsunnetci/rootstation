p = environment.get("CASE")
s = single("/work/t.mp3")
tls = http.transport.ssl(certificate="/work/ca.pem")
def out(~port=8000, ~transport=http.transport.unix, ~method="source", ~chunked=false, ~format="", e) =
  output.icecast(e, host="yayin.test.local", port=port, transport=transport, method=method, chunked=chunked, format=format, password="loadtest", mount="/test0000/live", s)
end
if p == "aac" then output.icecast(%ffmpeg(format="adts", %audio(codec="aac", b="96k")), format="audio/aac", host="yayin.test.local", password="loadtest", mount="/test0000/live", s)
elsif p == "put" then out(method="put", chunked=true, %mp3(bitrate=128))
elsif p == "tls" then out(port=443, transport=tls, %mp3(bitrate=128))
else out(%mp3(bitrate=128)) end
