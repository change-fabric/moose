# Stub of the agent-inbox reference client for scripts/qa-inbox_test.sh:
# records each POST to QA_INBOX_RECORD instead of calling the network, and
# answers GET messages/<ROLE> from the fixture QA_INBOX_MESSAGES in one page.
module CfInboxRemote
  Res = Struct.new(:code, :body)
  module_function

  def request(method, path, body: '', query: nil)
    if method == 'GET'
      role = path.delete_prefix('messages/')
      msgs = query ? [] : JSON.parse(File.read(ENV.fetch('QA_INBOX_MESSAGES'))).fetch(role, [])
      return Res.new('200', JSON.generate(messages: msgs, cursor: msgs.empty? ? query&.fetch(:since) : 'end'))
    end
    File.write(ENV.fetch('QA_INBOX_RECORD'), JSON.generate(method: method, path: path, body: JSON.parse(body.to_s.empty? ? '{}' : body),
                                                            party: ENV['CF_INBOX_PARTY']))
    Res.new('201', '{}')
  end

  def check!(res) = res
  def run(argv) = abort("stub: unexpected passthrough #{argv.inspect}")
end
