# Stub of the agent-inbox reference client for scripts/qa-inbox_test.sh:
# records each request to QA_INBOX_RECORD instead of calling the network.
module CfInboxRemote
  Res = Struct.new(:code, :body)
  module_function

  def request(method, path, body: '', query: nil)
    File.write(ENV.fetch('QA_INBOX_RECORD'), JSON.generate(method: method, path: path, body: JSON.parse(body.to_s.empty? ? '{}' : body),
                                                            party: ENV['CF_INBOX_PARTY']))
    Res.new('201', '{}')
  end

  def check!(res) = res
  def run(argv) = abort("stub: unexpected passthrough #{argv.inspect}")
end
